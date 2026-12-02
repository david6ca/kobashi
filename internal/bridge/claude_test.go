package bridge

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnthropicToOpenAIPreservesTextAlongsideToolResult(t *testing.T) {
	req := object{
		"model": "claude-sonnet-4-6",
		"messages": []any{
			object{
				"role": "user",
				"content": []any{
					object{"type": "tool_result", "tool_use_id": "toolu_1", "content": "file contents"},
					object{"type": "text", "text": "<system-reminder>keep going</system-reminder>"},
				},
			},
		},
	}

	out := anthropicToOpenAI(req)
	msgs := arr(out["messages"])
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages (tool + follow-up user), got %d: %#v", len(msgs), msgs)
	}
	toolMsg := obj(msgs[0])
	if str(toolMsg["role"]) != "tool" || str(toolMsg["tool_call_id"]) != "toolu_1" || str(toolMsg["content"]) != "file contents" {
		t.Fatalf("unexpected tool message: %#v", toolMsg)
	}
	userMsg := obj(msgs[1])
	if str(userMsg["role"]) != "user" || str(userMsg["content"]) != "<system-reminder>keep going</system-reminder>" {
		t.Fatalf("unexpected follow-up user message: %#v", userMsg)
	}
}

func TestAnthropicToOpenAIAdaptiveThinkingDefaultsEffort(t *testing.T) {
	req := object{
		"model":    "claude-opus-4-6",
		"thinking": object{"type": "adaptive"},
		"messages": []any{object{"role": "user", "content": "hi"}},
	}

	out := anthropicToOpenAI(req)
	if str(out["reasoning_effort"]) != "high" {
		t.Fatalf("expected reasoning_effort=high for adaptive thinking, got %q", str(out["reasoning_effort"]))
	}

	// Explicit output_config.effort still wins over adaptive default.
	req["output_config"] = object{"effort": "low"}
	out = anthropicToOpenAI(req)
	if str(out["reasoning_effort"]) != "low" {
		t.Fatalf("expected explicit output_config.effort=low to win, got %q", str(out["reasoning_effort"]))
	}
}

func TestAnthropicResponseReasoningContentAndCachedTokens(t *testing.T) {
	oai := object{
		"id": "chatcmpl_1",
		"choices": []any{
			object{
				"finish_reason": "stop",
				"message": object{
					"role":              "assistant",
					"reasoning_content": "step by step",
					"content":           "done",
				},
			},
		},
		"usage": object{
			"prompt_tokens":     1000,
			"completion_tokens": 200,
			"prompt_tokens_details": object{
				"cached_tokens": 400,
			},
		},
	}

	resp := anthropicResponse(oai, "claude-sonnet-4-6[1m]")
	if str(resp["model"]) != "claude-sonnet-4-6[1m]" {
		t.Fatalf("expected requested model preserved, got %q", str(resp["model"]))
	}
	blocks := arr(resp["content"])
	if len(blocks) != 2 {
		t.Fatalf("expected thinking + text blocks, got %#v", blocks)
	}
	if str(obj(blocks[0])["type"]) != "thinking" || str(obj(blocks[0])["thinking"]) != "step by step" {
		t.Fatalf("expected reasoning_content mapped to thinking block, got %#v", blocks[0])
	}
	usage := obj(resp["usage"])
	if number(usage["input_tokens"]) != 600 || number(usage["cache_read_input_tokens"]) != 400 || number(usage["output_tokens"]) != 200 {
		t.Fatalf("unexpected usage: %#v", usage)
	}
}

func TestTranslateStreamStopsAtDoneSupportsReasoningContentAndCachedUsage(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"reasoning_content":"hmm"}}]}`,
		``,
		`data: {"choices":[{"delta":{"content":"hello"}}]}`,
		``,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":500,"completion_tokens":40,"prompt_tokens_details":{"cached_tokens":150}}}`,
		``,
		`data: [DONE]`,
		``,
		`data: {"choices":[{"delta":{"content":"should-be-ignored"}}]}`,
		``,
	}, "\n")

	rec := httptest.NewRecorder()
	if err := translateStream(strings.NewReader(sse), rec, "claude-sonnet-4-6[1m]", 100); err != nil {
		t.Fatalf("translateStream returned error: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"model":"claude-sonnet-4-6[1m]"`) {
		t.Fatalf("expected requested model in message_start, got:\n%s", body)
	}
	if !strings.Contains(body, `"thinking":"hmm"`) {
		t.Fatalf("expected reasoning_content delta, got:\n%s", body)
	}
	if strings.Contains(body, "should-be-ignored") {
		t.Fatalf("expected stream to stop at [DONE], got:\n%s", body)
	}
	if !strings.Contains(body, `"input_tokens":350`) || !strings.Contains(body, `"cache_read_input_tokens":150`) {
		t.Fatalf("expected uncached input_tokens=350 and cache_read_input_tokens=150, got:\n%s", body)
	}
}

func TestClaudeProxyPreservesRequestedModel(t *testing.T) {
	app := testApp(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/chat/completions" {
			return response(200, object{
				"id": "chatcmpl_preserve",
				"choices": []any{
					object{
						"finish_reason": "stop",
						"message":       object{"role": "assistant", "content": "ok"},
					},
				},
				"usage": object{"prompt_tokens": 10, "completion_tokens": 5},
			}), nil
		}
		return response(404, object{"error": object{"message": "not found"}}), nil
	})
	app.mu.Lock()
	app.state.Claude = true
	app.state.Token = "ghu_test"
	app.bearer = "tok"
	app.expiry = float64(1<<50)
	app.mu.Unlock()

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-6[1m]","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
	rec := httptest.NewRecorder()
	app.claude(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp object
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if str(resp["model"]) != "claude-sonnet-4-6[1m]" {
		t.Fatalf("expected client-requested model preserved, got %q", str(resp["model"]))
	}
}
