//go:build !appstore

package bridge

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func workBuddyNamedModels() []object {
	return []object{
		{"id": "gpt-responses", "name": "GPT Responses", "supported_endpoints": []any{"/responses"},
			"capabilities": object{"type": "chat", "supports": object{"tool_calls": true, "streaming": true, "vision": true, "reasoning_effort": []any{"low", "medium", "high"}},
				"limits": object{"max_prompt_tokens": 64000, "max_output_tokens": 8192}}},
		{"id": defaultClaude, "name": "Claude Sonnet", "supported_endpoints": []any{"/chat/completions"}},
	}
}

func TestWorkBuddyImportsRealCatalogAndCapabilities(t *testing.T) {
	a := workBuddyTestApp(t, nil)
	a.rawModels = append(workBuddyNamedModels(),
		object{"id": "embedding", "capabilities": object{"type": "embedding"}, "supported_endpoints": []any{"/responses"}},
		object{"id": "disabled", "policy": object{"state": "disabled"}, "supported_endpoints": []any{"/responses"}},
		object{"id": "gpt-internal", "name": "Internal only", "supported_endpoints": []any{"/responses"}},
		object{"id": "not-a-tool-model", "capabilities": object{"supports": object{"tool_calls": false}}, "supported_endpoints": []any{"/responses"}})
	if err := a.toggleWorkBuddy(); err != nil {
		t.Fatal(err)
	}
	doc, err := a.readWorkBuddyModels()
	if err != nil || len(doc.models) != 2 {
		t.Fatal("incorrect imported catalog size", err, len(doc.models))
	}
	var found object
	for _, entry := range doc.models {
		if obj(entry)["id"] == "modelbridge/gpt-responses" {
			found = obj(entry)
		}
	}
	if found == nil || found["name"] != "GPT Responses" || found["supportsImages"] != true || found["supportsReasoning"] != true ||
		found["onlyReasoning"] != true || number(found["maxInputTokens"]) != 64000 || nested(found, "reasoning", "defaultEffort") != "medium" {
		t.Fatal("real model names/capabilities were not imported")
	}
	before, _ := os.Stat(a.workBuddyConfigPath())
	if err := a.injectWorkBuddy(); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(a.workBuddyConfigPath())
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("unchanged catalog was rewritten")
	}
	w := httptest.NewRecorder()
	a.workBuddy(w, copilotRequest("GET", "/v1/models", ""))
	var catalog object
	if json.Unmarshal(w.Body.Bytes(), &catalog) != nil || len(arr(catalog["data"])) != 2 || !strings.Contains(w.Body.String(), "modelbridge/gpt-responses") {
		t.Fatal("API directory did not expose actual models", w.Code)
	}
	for _, value := range arr(catalog["data"]) {
		model := obj(value)
		if model["id"] == workBuddyModelID || model["name"] == "ModelBridge" || strings.Contains(str(model["name"]), "Auto") {
			t.Fatal("provider was exposed as a virtual model")
		}
	}
}

func TestWorkBuddyRemovesManagedPlaceholderOnUpgrade(t *testing.T) {
	for _, version := range []string{"single-model", "auto-model"} {
		t.Run(version, func(t *testing.T) {
			a := workBuddyTestApp(t, nil)
			a.rawModels = workBuddyNamedModels()
			name := "ModelBridge"
			if version == "auto-model" {
				name = "ModelBridge · Auto"
			}
			legacy := object{"id": workBuddyModelID, "name": name, "url": a.WorkBuddyURL() + "/chat/completions", "apiKey": "PROXY_MANAGED"}
			if err := writeJSON(a.workBuddyConfigPath(), []any{legacy}); err != nil {
				t.Fatal(err)
			}
			saved := workBuddyRestore{Managed: legacy}
			if version == "auto-model" {
				saved = workBuddyRestore{Models: []workBuddyModelRestore{{Managed: legacy}}}
			}
			if err := writeJSON(a.path("workbuddy-restore.json"), saved); err != nil {
				t.Fatal(err)
			}
			if err := a.injectWorkBuddy(); err != nil {
				t.Fatal(err)
			}
			doc, err := a.readWorkBuddyModels()
			if err != nil || len(doc.models) != 2 {
				t.Fatal("actual models were not imported", err)
			}
			for _, item := range doc.models {
				if obj(item)["id"] == workBuddyModelID {
					t.Fatal("old placeholder remained in WorkBuddy's picker")
				}
			}
			if !contains(stringsOf(obj(doc.models[0])["aliases"]), workBuddyModelID) {
				t.Fatal("saved WorkBuddy selection has no migration to a concrete model")
			}
			if err := a.restoreWorkBuddy(); err != nil {
				t.Fatal(err)
			}
			doc, err = a.readWorkBuddyModels()
			if err != nil || len(doc.models) != 0 {
				t.Fatal("restoration recreated the placeholder", err)
			}
		})
	}
}

func TestWorkBuddySwitchesBetweenActualModels(t *testing.T) {
	var upstreamModels []string
	a := workBuddyTestApp(t, func(r *http.Request) (*http.Response, error) {
		var body object
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		model := str(body["model"])
		upstreamModels = append(upstreamModels, model)
		if model == "gpt-responses" && r.URL.Path == "/v1/responses" {
			return response(200, object{"status": "completed", "output": []any{object{"type": "message", "content": []any{object{"type": "output_text", "text": model}}}}}), nil
		}
		if model == defaultClaude && r.URL.Path == "/chat/completions" {
			return response(200, object{"choices": []any{object{"message": object{"role": "assistant", "content": model}, "finish_reason": "stop"}}}), nil
		}
		t.Fatalf("model selection did not choose its exact upstream endpoint: %s %s", model, r.URL.Path)
		return nil, nil
	})
	a.rawModels = workBuddyNamedModels()
	a.state.WorkBuddy = true
	for _, model := range []string{"gpt-responses", defaultClaude, "gpt-responses"} {
		body := object{"model": workBuddyModelPrefix + model, "messages": []any{object{"role": "user", "content": "hello"}}}
		w := httptest.NewRecorder()
		a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", string(jsonBytes(body))))
		var result object
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || w.Code != 200 || nested(obj(arr(result["choices"])[0]), "message", "content") != model {
			t.Fatal("switching models returned a different model's result", w.Code)
		}
	}
	if strings.Join(upstreamModels, ",") != "gpt-responses,"+defaultClaude+",gpt-responses" {
		t.Fatal("selection was replaced by automatic routing")
	}
	w := httptest.NewRecorder()
	a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", `{"model":"modelbridge","messages":[{"role":"user","content":"hello"}]}`))
	if w.Code != 400 || len(upstreamModels) != 3 || !strings.Contains(w.Body.String(), "Select a specific model") {
		t.Fatal("legacy virtual model silently chose a real model")
	}
}

func TestWorkBuddyCatalogMigrationAndAccountChangesPreserveEdits(t *testing.T) {
	a := workBuddyTestApp(t, nil)
	a.rawModels = workBuddyNamedModels()
	legacy := object{"id": workBuddyModelID, "name": "ModelBridge", "vendor": "custom",
		"url": a.WorkBuddyURL() + "/chat/completions", "apiKey": "PROXY_MANAGED"}
	original := object{"id": workBuddyModelID, "name": "User's previous model", "sequence": json.Number("9007199254740993")}
	if err := writeJSON(a.workBuddyConfigPath(), []any{legacy, object{"id": "unrelated"}}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(a.path("workbuddy-restore.json"), workBuddyRestore{Original: original, Managed: legacy}); err != nil {
		t.Fatal(err)
	}
	a.state.WorkBuddy = true
	if err := a.injectWorkBuddy(); err != nil {
		t.Fatal(err)
	}
	doc, _ := a.readWorkBuddyModels()
	for _, item := range doc.models {
		if obj(item)["id"] == "modelbridge/gpt-responses" {
			obj(item)["name"] = "User edited this"
		}
	}
	if err := a.writeWorkBuddyModels(doc); err != nil {
		t.Fatal(err)
	}
	a.rawModels = []object{{"id": "new-account-model", "name": "Other account", "supported_endpoints": []any{"/responses"}}}
	if err := a.injectWorkBuddy(); err != nil {
		t.Fatal(err)
	}
	doc, _ = a.readWorkBuddyModels()
	ids := map[string]object{}
	for _, item := range doc.models {
		ids[str(obj(item)["id"])] = obj(item)
	}
	if ids["modelbridge/new-account-model"] == nil || ids["modelbridge/"+defaultClaude] != nil || ids["modelbridge/gpt-responses"]["name"] != "User edited this" {
		t.Fatal("source change did not replace managed catalog or preserve user edits")
	}
	if err := a.toggleWorkBuddy(); err != nil {
		t.Fatal(err)
	}
	doc, _ = a.readWorkBuddyModels()
	if len(doc.models) != 3 || !bytes.Equal(jsonBytes(doc.models[0]), jsonBytes(original)) {
		t.Fatal("legacy original or user-edited model was lost during restoration")
	}
}

func TestWorkBuddyWatcherUpdatesCatalogWithoutAgentIntervention(t *testing.T) {
	a := workBuddyTestApp(t, nil)
	if err := a.toggleWorkBuddy(); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.rawModels = []object{{"id": "changed-source", "name": "Changed source", "supported_endpoints": []any{"/responses"}}}
	a.rawAt = time.Now()
	a.mu.Unlock()
	a.startWorkBuddyWatcher()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(a.workBuddyConfigPath())
		if err == nil && bytes.Contains(data, []byte("modelbridge/changed-source")) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("running app did not synchronize the changed source")
}

func TestWorkBuddyRoutesExactNamedResponsesModel(t *testing.T) {
	calls := 0
	a := workBuddyTestApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		var body object
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if r.URL.Path != "/v1/responses" || body["model"] != "gpt-responses" || body["messages"] != nil || body["stream"] != false ||
			nested(body, "reasoning", "effort") != "high" || number(body["max_output_tokens"]) != 1200 {
			t.Fatal("named model or Responses request parameters changed")
		}
		input := arr(body["input"])
		if len(input) != 4 || obj(input[1])["type"] != "function_call" || obj(input[2])["type"] != "function_call_output" ||
			nested(obj(input[3]), "content") == nil || obj(arr(body["tools"])[0])["name"] != "read_file" {
			t.Fatal("tool history, tool definitions or image input were lost")
		}
		return response(200, object{"id": "response-test", "status": "completed", "output": []any{
			object{"type": "message", "content": []any{object{"type": "output_text", "text": "done"}}},
			object{"type": "function_call", "call_id": "next", "name": "read_file", "arguments": `{"path":"b"}`}},
			"usage": object{"input_tokens": 20, "output_tokens": 5, "total_tokens": 25}}), nil
	})
	a.rawModels = workBuddyNamedModels()
	a.state.WorkBuddy = true
	body := `{"model":"modelbridge/gpt-responses","reasoning_effort":"high","max_tokens":1200,"messages":[{"role":"user","content":"read"},{"role":"assistant","content":null,"tool_calls":[{"id":"prior","type":"function","function":{"name":"read_file","arguments":"{}"}}]},{"role":"tool","tool_call_id":"prior","content":"file contents"},{"role":"user","content":[{"type":"text","text":"and this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,test"}}]}],"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]}`
	w := httptest.NewRecorder()
	a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", body))
	var result object
	_ = json.Unmarshal(w.Body.Bytes(), &result)
	choice := obj(arr(result["choices"])[0])
	if w.Code != 200 || nested(choice, "message", "content") != "done" || choice["finish_reason"] != "tool_calls" ||
		len(arr(nested(choice, "message", "tool_calls"))) != 1 || number(nested(result, "usage", "total_tokens")) != 25 || calls != 1 {
		t.Fatal("Responses result was not converted to WorkBuddy's Chat format", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", `{"model":"modelbridge/unavailable","messages":[]}`))
	if w.Code != 400 || calls != 1 {
		t.Fatal("unavailable named model silently fell back")
	}
}

func TestWorkBuddyResponsesStreamingToolsAndInterruptedStreams(t *testing.T) {
	events := []object{
		{"type": "response.created", "response": object{"id": "resp-test"}},
		{"type": "response.output_text.delta", "output_index": 0, "delta": "hello"},
		{"type": "response.output_item.added", "output_index": 1, "item": object{"type": "function_call", "call_id": "call-one", "name": "read_file", "arguments": ""}},
		{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": `{"path":`},
		{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": `"test"}`},
		{"type": "response.output_item.done", "output_index": 1, "item": object{"type": "function_call", "call_id": "call-one", "name": "read_file", "arguments": `{"path":"test"}`}},
		{"type": "response.completed", "response": object{"status": "completed", "usage": object{"input_tokens": 10, "output_tokens": 2, "total_tokens": 12}}},
	}
	var stream strings.Builder
	for _, event := range events {
		stream.WriteString("data: " + string(jsonBytes(event)) + "\n\n")
	}
	a := workBuddyTestApp(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream.String()))}, nil
	})
	a.rawModels = workBuddyNamedModels()
	a.state.WorkBuddy = true
	w := httptest.NewRecorder()
	a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", `{"model":"modelbridge/gpt-responses","stream":true,"messages":[{"role":"user","content":"read"}]}`))
	arguments, content, finish := "", "", ""
	_ = readSSE(strings.NewReader(w.Body.String()), func(e sseEvent) error {
		chunk, _ := e.data()
		if chunk == nil {
			return nil
		}
		choice := obj(arr(chunk["choices"])[0])
		content += str(nested(choice, "delta", "content"))
		for _, call := range arr(nested(choice, "delta", "tool_calls")) {
			arguments += str(nested(call, "function", "arguments"))
		}
		if choice["finish_reason"] != nil {
			finish = str(choice["finish_reason"])
		}
		return nil
	})
	if w.Code != 200 || content != "hello" || arguments != `{"path":"test"}` || finish != "tool_calls" || !strings.Contains(w.Body.String(), "[DONE]") {
		t.Fatal("streaming text or function arguments changed", w.Body.String())
	}
	for _, source := range []string{
		"data: " + string(jsonBytes(events[1])) + "\n\n",
		`data: {"type":"response.failed","response":{"error":{"message":"quota failed"}}}` + "\n\n",
	} {
		w = httptest.NewRecorder()
		if _, err := workBuddyChatStream(strings.NewReader(source), w, "modelbridge/gpt-responses"); err == nil || strings.Contains(w.Body.String(), "[DONE]") {
			t.Fatal("failed or truncated stream appeared successful")
		}
	}
}

func TestWorkBuddyFailureBeforeAndAfterOutput(t *testing.T) {
	for _, tc := range []struct {
		name, delta string
		status      int
	}{
		{"before output", "", 502},
		{"after text", `{"type":"response.output_text.delta","delta":"hello"}`, 200},
		{"after tool", `{"type":"response.output_item.added","item":{"type":"function_call","call_id":"c","name":"read_file","arguments":""}}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			a := workBuddyTestApp(t, func(r *http.Request) (*http.Response, error) {
				calls++
				stream := "data: " + `{"type":"response.created","response":{"id":"r"}}` + "\n\n"
				if tc.delta != "" {
					stream += "data: " + tc.delta + "\n\n"
				}
				stream += "data: " + `{"type":"response.failed","response":{"error":{"message":"quota exhausted"}}}` + "\n\n"
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
			})
			a.rawModels = workBuddyNamedModels()
			a.state.WorkBuddy = true
			w := httptest.NewRecorder()
			a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", `{"model":"modelbridge/gpt-responses","stream":true,"messages":[]}`))
			if calls != 1 || w.Code != tc.status || !strings.Contains(w.Body.String(), "quota exhausted") || strings.Contains(w.Body.String(), "[DONE]") {
				t.Fatal(calls, w.Code, w.Body.String())
			}
			if tc.status == 502 {
				if !json.Valid(w.Body.Bytes()) || w.Result().Header.Get("Content-Type") != "application/json" {
					t.Fatal(w.Result().Header, w.Body.String())
				}
			} else if w.Result().Header.Get("Content-Type") != "text/event-stream" || !strings.Contains(w.Body.String(), "upstream_stream_interrupted") {
				t.Fatal(w.Body.String())
			}
		})
	}
}

func TestWorkBuddyPrefersChatForDualProtocolModel(t *testing.T) {
	calls := 0
	a := workBuddyTestApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		var body object
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/chat/completions" || body["model"] != "gpt-responses" || body["messages"] == nil {
			t.Fatal(r.URL.Path, body, err)
		}
		return response(200, object{"choices": []any{object{"message": object{"content": "native chat"}}}}), nil
	})
	a.rawModels = workBuddyNamedModels()
	a.rawModels[0]["supported_endpoints"] = []any{"/responses", "/chat/completions"}
	a.state.WorkBuddy = true
	w := httptest.NewRecorder()
	a.workBuddy(w, copilotRequest("POST", "/v1/chat/completions", `{"model":"modelbridge/gpt-responses","messages":[]}`))
	if calls != 1 || w.Code != 200 || !strings.Contains(w.Body.String(), "native chat") {
		t.Fatal(calls, w.Code, w.Body.String())
	}
}
