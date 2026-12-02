package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestClassifyCopilotRequest(t *testing.T) {
	cases := []struct {
		name            string
		path            string
		body            object
		wantInitiator   string
		wantInteraction string
	}{
		{
			name:          "chat user turn",
			path:          "/chat/completions",
			body:          object{"model": "gpt-5.4", "messages": []any{object{"role": "user", "content": "hello"}}},
			wantInitiator: "user",
		},
		{
			name: "chat tool continuation",
			path: "/chat/completions",
			body: object{"model": "gpt-5.4", "messages": []any{
				object{"role": "user", "content": "run ls"},
				object{"role": "assistant", "content": ""},
				object{"role": "tool", "tool_call_id": "1", "content": "ok"},
			}},
			wantInitiator: "agent",
		},
		{
			name: "chat user message with tool_result block",
			path: "/chat/completions",
			body: object{"model": "gpt-5.4", "messages": []any{
				object{"role": "user", "content": []any{object{"type": "tool_result", "tool_use_id": "1", "content": "ok"}}},
			}},
			wantInitiator: "agent",
		},
		{
			name: "chat subagent marker",
			path: "/chat/completions",
			body: object{"model": "gpt-5.4", "messages": []any{
				object{"role": "user", "content": "<!-- __SUBAGENT_MARKER__ --> task"},
			}},
			wantInitiator:   "agent",
			wantInteraction: "conversation-subagent",
		},
		{
			name: "chat capability probe",
			path: "/chat/completions",
			body: object{
				"model":    "gpt-5.4",
				"messages": []any{object{"role": "user", "content": "ping"}},
				"tools":    []any{object{"type": "function", "function": object{"name": probeTool}}},
			},
			wantInitiator: "agent",
		},
		{
			name:          "responses user turn",
			path:          "/responses",
			body:          object{"model": "gpt-5.4", "input": []any{object{"role": "user", "content": "hi"}}},
			wantInitiator: "user",
		},
		{
			name: "responses function_call_output continuation",
			path: "/responses",
			body: object{"model": "gpt-5.4", "input": []any{
				object{"role": "user", "content": "hi"},
				object{"type": "function_call_output", "call_id": "c1", "output": "done"},
			}},
			wantInitiator: "agent",
		},
		{
			name:          "responses compact endpoint",
			path:          "/responses/compact",
			body:          object{"model": "gpt-5.4", "input": []any{object{"role": "user", "content": "hi"}}},
			wantInitiator: "agent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.body)
			initiator, interaction := classifyCopilotRequest(tc.path, raw)
			if initiator != tc.wantInitiator || interaction != tc.wantInteraction {
				t.Fatalf("got (%q, %q), want (%q, %q)", initiator, interaction, tc.wantInitiator, tc.wantInteraction)
			}
		})
	}
}

func TestCopilotWithRetryInjectsInitiatorHeaders(t *testing.T) {
	var seenInitiator, seenInteraction string
	app := testApp(t, func(r *http.Request) (*http.Response, error) {
		seenInitiator = r.Header.Get("X-Initiator")
		seenInteraction = r.Header.Get("X-Interaction-Type")
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
		}, nil
	})
	app.state = session{Token: "tok", Username: "tester"}
	app.bearer, app.expiry = "bearer", 1<<60

	payload := jsonBytes(object{"model": "gpt-5.4", "messages": []any{
		object{"role": "user", "content": "<!-- __SUBAGENT_MARKER__ --> work"},
	}})
	res, err := app.copilotWithRetry(context.Background(), "POST", "/chat/completions", payload, nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if seenInitiator != "agent" || seenInteraction != "conversation-subagent" {
		t.Fatalf("expected agent/conversation-subagent headers, got (%q, %q)", seenInitiator, seenInteraction)
	}
}

func TestInspectCopilotRequestStreamAndCompact(t *testing.T) {
	stream, initiator, interaction := inspectCopilotRequest("/v1/responses", []byte(`{"stream":true,"input":[{"role":"user","content":"hi"}]}`))
	if !stream || initiator != "user" || interaction != "" {
		t.Fatalf("got (%t, %q, %q), want (true, user, \"\")", stream, initiator, interaction)
	}
	stream, initiator, interaction = inspectCopilotRequest("/v1/responses/compact", nil)
	if stream || initiator != "agent" || interaction != "" {
		t.Fatalf("got (%t, %q, %q), want (false, agent, \"\")", stream, initiator, interaction)
	}
}
