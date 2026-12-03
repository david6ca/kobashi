package bridge

import (
	"bytes"
	"strings"
	"testing"
)

func TestCodexChatGeminiThoughtSignatureRoundTripAndFallback(t *testing.T) {
	store := &chatSignatureStore{}
	names := chatToolNames{"exec_command": {"", "exec_command"}}
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":\"ls\"}"},"extra_content":{"google":{"thought_signature":"sig-real-123"}}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	var out bytes.Buffer
	if _, err := chatEventsWithSignatures(strings.NewReader(sse), &out, "gemini-4-neon", names, nil, false, store); err != nil {
		t.Fatalf("chatEventsWithSignatures failed: %v", err)
	}

	// Next turn from Codex omits unknown fields like extra_content; store must restore it.
	req := object{
		"model": "gemini-4-neon",
		"input": []any{
			object{"type": "message", "role": "user", "content": "list files"},
			object{"type": "function_call", "call_id": "call_1", "name": "exec_command", "arguments": `{"cmd":"ls"}`},
			object{"type": "function_call_output", "call_id": "call_1", "output": "a.txt"},
		},
	}
	chatReq, _, _, err := chatMessagesWithSignatures(req, store)
	if err != nil {
		t.Fatalf("chatMessagesWithSignatures failed: %v", err)
	}
	msgs := arr(chatReq["messages"])
	assistant := obj(msgs[1])
	gotSig := str(nested(arr(assistant["tool_calls"])[0], "extra_content", "google", "thought_signature"))
	if gotSig != "sig-real-123" {
		t.Fatalf("expected restored thought_signature sig-real-123, got %q", gotSig)
	}

	// With an empty store (e.g. after restart), fallback fills only the first tool_call
	// of each assistant step in the current turn (after the last user message).
	multiTurn := object{
		"model": "google/gemini-4-neon",
		"input": []any{
			object{"type": "message", "role": "user", "content": "turn 1"},
			object{"type": "function_call", "call_id": "old_call", "name": "exec_command", "arguments": `{}`},
			object{"type": "function_call_output", "call_id": "old_call", "output": "ok"},
			object{"type": "message", "role": "user", "content": "turn 2"},
			object{"type": "function_call", "call_id": "cur_1", "name": "exec_command", "arguments": `{}`},
			object{"type": "function_call", "call_id": "cur_2", "name": "exec_command", "arguments": `{}`},
			object{"type": "function_call_output", "call_id": "cur_1", "output": "ok1"},
			object{"type": "function_call_output", "call_id": "cur_2", "output": "ok2"},
		},
	}
	chatReq, _, _, err = chatMessagesWithSignatures(multiTurn, &chatSignatureStore{})
	if err != nil {
		t.Fatalf("multi-turn chatMessagesWithSignatures failed: %v", err)
	}
	msgs = arr(chatReq["messages"])
	// Turn 1 assistant (index 1) must stay untouched.
	oldCall := obj(arr(obj(msgs[1])["tool_calls"])[0])
	if oldCall["extra_content"] != nil {
		t.Fatalf("previous turn tool_call should not receive fallback: %#v", oldCall)
	}
	// Turn 2 assistant (index 4): first call gets fallback, second parallel call stays untouched.
	curCalls := arr(obj(msgs[4])["tool_calls"])
	if str(nested(curCalls[0], "extra_content", "google", "thought_signature")) != geminiSkipThoughtSignature {
		t.Fatalf("expected fallback signature on first current-turn call, got %#v", curCalls[0])
	}
	if obj(curCalls[1])["extra_content"] != nil {
		t.Fatalf("second parallel tool_call should not receive fallback: %#v", curCalls[1])
	}

	// Non-Gemini 3+ models must not receive fallback signatures.
	for _, model := range []string{"gpt-5.4", "gemini-2.5-pro"} {
		other := clone(req)
		other["model"] = model
		chatReq, _, _, err = chatMessagesWithSignatures(other, &chatSignatureStore{})
		if err != nil {
			t.Fatal(err)
		}
		if obj(arr(obj(arr(chatReq["messages"])[1])["tool_calls"])[0])["extra_content"] != nil {
			t.Fatalf("model %s should not receive Gemini thought_signature fallback", model)
		}
	}
}

func TestCodexChatGeminiToolSchemaNormalization(t *testing.T) {
	body := object{
		"model": "gemini-4-neon",
		"input": []any{object{"type": "message", "role": "user", "content": "hi"}},
		"tools": []any{
			object{
				"type": "function",
				"name": "create_worktree",
				"parameters": object{
					"type":     "OBJECT",
					"required": nil,
					"properties": object{
						"allowAsync": object{
							"type":        "boolean",
							"enum":        []any{true},
							"description": "Run asynchronously",
						},
						"mode": object{
							"type": "string",
							"enum": []any{"fast", 123},
						},
						"items": object{
							"type": "ARRAY",
						},
					},
				},
			},
			object{
				"type":       "function",
				"name":       "no_params",
				"parameters": nil,
			},
		},
	}

	chatReq, _, _, err := chatMessages(body)
	if err != nil {
		t.Fatalf("chatMessages failed: %v", err)
	}
	tools := arr(chatReq["tools"])
	p0 := obj(nested(tools[0], "function", "parameters"))
	if str(p0["type"]) != "object" {
		t.Fatalf("expected lowercase object type, got %#v", p0["type"])
	}
	if _, hasReq := p0["required"]; hasReq {
		t.Fatalf("expected null required to be stripped: %#v", p0)
	}
	allowAsync := obj(nested(p0, "properties", "allowAsync"))
	if _, hasEnum := allowAsync["enum"]; hasEnum {
		t.Fatalf("expected non-string boolean enum removed for Gemini: %#v", allowAsync)
	}
	if !strings.Contains(str(allowAsync["description"]), "Allowed values: true") {
		t.Fatalf("expected allowed values hint in description, got %q", str(allowAsync["description"]))
	}
	mode := obj(nested(p0, "properties", "mode"))
	if got := arr(mode["enum"]); len(got) != 1 || got[0] != "fast" {
		t.Fatalf("expected string-only enum [\"fast\"], got %#v", got)
	}
	itemsProp := obj(nested(p0, "properties", "items"))
	if str(itemsProp["type"]) != "array" || obj(itemsProp["items"]) == nil {
		t.Fatalf("expected normalized array with items object, got %#v", itemsProp)
	}
	p1 := obj(nested(tools[1], "function", "parameters"))
	if str(p1["type"]) != "object" || obj(p1["properties"]) == nil {
		t.Fatalf("expected default object schema for nil parameters, got %#v", p1)
	}

	// Non-Gemini model preserves non-string enum.
	nonGemini := clone(body)
	nonGemini["model"] = "gpt-5.4"
	chatReq, _, _, err = chatMessages(nonGemini)
	if err != nil {
		t.Fatal(err)
	}
	allowAsyncGPT := obj(nested(arr(chatReq["tools"])[0], "function", "parameters", "properties", "allowAsync"))
	if len(arr(allowAsyncGPT["enum"])) != 1 {
		t.Fatalf("expected non-Gemini model to preserve boolean enum, got %#v", allowAsyncGPT)
	}
}

func TestCodexChatHandlesCompactionToolSearchAndRefusal(t *testing.T) {
	body := object{
		"model": "gemini-4-neon",
		"input": []any{
			object{"type": "compaction", "encrypted_content": "opaque"},
			object{"type": "message", "role": "user", "content": []any{
				object{"type": "input_text", "text": "find tools"},
				object{"type": "refusal", "refusal": "note"},
			}},
			object{"type": "tool_search_call", "call_id": "ts_1", "arguments": object{"query": "worktree"}},
			object{"type": "tool_search_output", "call_id": "ts_1", "tools": []any{object{"name": "create_worktree"}}},
		},
	}
	chatReq, _, _, err := chatMessages(body)
	if err != nil {
		t.Fatalf("expected compaction/tool_search/refusal to succeed, got %v", err)
	}
	msgs := arr(chatReq["messages"])
	if len(msgs) != 3 {
		t.Fatalf("expected 3 chat messages (user, assistant tool_search, tool output), got %d: %#v", len(msgs), msgs)
	}
	if str(obj(msgs[1])["role"]) != "assistant" || str(obj(msgs[2])["role"]) != "tool" {
		t.Fatalf("unexpected message roles: %#v", msgs)
	}
}

func TestCodexChatConvertsUnmatchedToolOutputsWithoutCallID(t *testing.T) {
	body := object{
		"model": "gemini-4-neon",
		"input": []any{
			object{"type": "message", "role": "user", "content": "check page"},
			object{
				"type":      "function_call_output",
				"id":        "fco_1",
				"name":      "codex_apps_open_page",
				"namespace": "agent",
				"output":    "page content",
			},
			object{
				"type":   "tool_search_output",
				"output": "search result without call_id",
			},
			object{"type": "function_call", "call_id": "call_1", "name": "exec", "arguments": `{"cmd":"ls"}`},
			object{"type": "function_call_output", "call_id": "call_1", "output": "ok"},
		},
	}
	chatReq, _, _, err := chatMessages(body)
	if err != nil {
		t.Fatalf("chatMessages failed: %v", err)
	}
	msgs := arr(chatReq["messages"])
	if len(msgs) != 5 {
		t.Fatalf("expected 5 messages, got %d: %#v", len(msgs), msgs)
	}
	if str(obj(msgs[1])["role"]) != "user" || str(obj(msgs[1])["content"]) != "[agent/codex_apps_open_page]\npage content" {
		t.Fatalf("expected synthetic function_call_output converted to user message, got %#v", msgs[1])
	}
	if str(obj(msgs[2])["role"]) != "user" || str(obj(msgs[2])["content"]) != "search result without call_id" {
		t.Fatalf("expected unmatched tool_search_output converted to user message, got %#v", msgs[2])
	}
	if str(obj(msgs[3])["role"]) != "assistant" {
		t.Fatalf("expected assistant tool call at index 3, got %#v", msgs[3])
	}
	if str(obj(msgs[4])["role"]) != "tool" || str(obj(msgs[4])["tool_call_id"]) != "call_1" {
		t.Fatalf("expected matched tool output preserved at index 4, got %#v", msgs[4])
	}
}
