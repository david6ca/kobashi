//go:build !appstore

package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func antigravityModels() []object {
	return []object{
		{
			"id":                  "gpt-5.4",
			"name":                "GPT-5.4",
			"supported_endpoints": []any{"/chat/completions", "/responses"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": true, "reasoning_effort": []any{"low", "medium", "high"}},
				"limits":   object{"max_context_window_tokens": 272000, "max_output_tokens": 128000},
			},
		},
		{
			"id":                  "gpt-5.3-codex",
			"name":                "GPT-5.3 Codex",
			"supported_endpoints": []any{"/responses"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": false, "reasoning_effort": []any{"low", "high"}},
				"limits":   object{"max_prompt_tokens": 200000, "max_output_tokens": 200000},
			},
		},
		{
			"id":                  "claude-sonnet-4.6",
			"name":                "Claude Sonnet 4.6",
			"supported_endpoints": []any{"/chat/completions"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": true},
				"limits":   object{"max_context_window_tokens": 200000, "max_output_tokens": 64000},
			},
		},
	}
}

func antigravityTestApp(t *testing.T, models []object, transport roundTripFunc) (*App, string) {
	t.Helper()
	a := testApp(t, transport)
	a.state = session{Token: "antigravity-test-account", Username: "tester"}
	a.bearer, a.expiry = "antigravity-test-bearer", float64(time.Now().Add(time.Hour).Unix())
	a.rawModels = models
	a.rawAt = time.Now()
	return a, a.options.Home
}

func antigravityCall(a *App, method, path string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.antigravity(rec, req)
	return rec
}

func TestAntigravityToggleInjectAndRestore(t *testing.T) {
	app, home := antigravityTestApp(t, antigravityModels(), nil)

	// Pre-populate unrelated keys in ~/.gemini/config/config.json to verify surgical preservation.
	geminiPath := filepath.Join(home, ".gemini", "config", "config.json")
	if err := writeJSON(geminiPath, object{"userSettings": object{"theme": "dark"}, "plugins": []any{"mcp-a"}}); err != nil {
		t.Fatal(err)
	}
	agyPath := filepath.Join(home, ".antigravity", "settings.json")

	// Enable Google Antigravity via control API.
	res := controlCall(app, "/api/toggle-antigravity", object{})
	if res.Code != 200 {
		t.Fatalf("toggle enable status=%d body=%s", res.Code, res.Body.String())
	}
	var toggleBody object
	_ = json.Unmarshal(res.Body.Bytes(), &toggleBody)
	if toggleBody["antigravityEnabled"] != true {
		t.Fatalf("expected antigravityEnabled=true, got %#v", toggleBody)
	}

	// Verify ~/.antigravity/settings.json was created with gateway & models.
	agyData, err := os.ReadFile(agyPath)
	if err != nil {
		t.Fatal("expected ~/.antigravity/settings.json to exist:", err)
	}
	var agyCfg object
	if err := json.Unmarshal(agyData, &agyCfg); err != nil {
		t.Fatal(err)
	}
	gw := obj(agyCfg["gateway"])
	if gw["enabled"] != true || gw["url"] != app.AntigravityURL() || gw["apiKey"] != "PROXY_MANAGED" || gw["wireProtocol"] != "openai" {
		t.Fatalf("unexpected ~/.antigravity/settings.json gateway: %#v", gw)
	}
	modelsCfg := obj(agyCfg["models"])
	list, _ := modelsCfg["list"].([]any)
	if len(list) != 3 || str(modelsCfg["defaultModelId"]) == "" {
		t.Fatalf("unexpected models config: %#v", modelsCfg)
	}
	// Verify maxOutputTokens < maxTokens clamping on gpt-5.3-codex (where both were 200000).
	for _, item := range list {
		m := obj(item)
		if m["modelId"] == "gpt-5.3-codex" {
			if number(m["maxOutputTokens"]) >= number(m["maxTokens"]) {
				t.Fatalf("expected maxOutputTokens < maxTokens, got %#v", m)
			}
		}
	}

	// Verify ~/.gemini/config/config.json preserved userSettings & plugins and set /v1 URL.
	gemData, err := os.ReadFile(geminiPath)
	if err != nil {
		t.Fatal(err)
	}
	var gemCfg object
	_ = json.Unmarshal(gemData, &gemCfg)
	if obj(gemCfg["userSettings"])["theme"] != "dark" {
		t.Fatalf("lost unrelated userSettings: %#v", gemCfg)
	}
	if obj(gemCfg["gateway"])["url"] != app.AntigravityURL()+"/v1" {
		t.Fatalf("unexpected gemini gateway url: %#v", gemCfg["gateway"])
	}

	// Disable Google Antigravity and verify clean surgical restore.
	res2 := controlCall(app, "/api/toggle-antigravity", object{})
	if res2.Code != 200 {
		t.Fatalf("toggle disable status=%d body=%s", res2.Code, res2.Body.String())
	}

	// Newly created ~/.antigravity/settings.json should be removed.
	if _, err := os.Stat(agyPath); !os.IsNotExist(err) {
		t.Fatalf("expected newly created %s to be deleted on restore", agyPath)
	}
	// Pre-existing ~/.gemini/config/config.json should remain without gateway/models.
	gemData, err = os.ReadFile(geminiPath)
	if err != nil {
		t.Fatal(err)
	}
	gemCfg = nil
	_ = json.Unmarshal(gemData, &gemCfg)
	if _, hasGW := gemCfg["gateway"]; hasGW {
		t.Fatalf("expected gateway removed on restore: %#v", gemCfg)
	}
	if _, hasModels := gemCfg["models"]; hasModels {
		t.Fatalf("expected models removed on restore: %#v", gemCfg)
	}
	if obj(gemCfg["userSettings"])["theme"] != "dark" {
		t.Fatalf("expected userSettings preserved on restore: %#v", gemCfg)
	}
}

func TestAntigravityProxyEndpointsAndTelemetry(t *testing.T) {
	var seenPath, seenModel string
	app, _ := antigravityTestApp(t, antigravityModels(), func(r *http.Request) (*http.Response, error) {
		seenPath = r.URL.Path
		body, _ := readObject(r.Body, 1<<20)
		seenModel = str(body["model"])
		var payload object
		if strings.HasSuffix(r.URL.Path, "/responses") {
			payload = object{
				"id": "resp_1", "status": "completed",
				"output": []any{object{"type": "message", "content": []any{object{"type": "output_text", "text": "from-responses"}}}},
			}
		} else {
			payload = object{
				"id": "chat_1", "object": "chat.completion", "model": seenModel,
				"choices": []any{object{"index": 0, "message": object{"role": "assistant", "content": "pong"}, "finish_reason": "stop"}},
			}
		}
		raw, _ := json.Marshal(payload)
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(raw)),
		}, nil
	})

	if err := app.toggleAntigravity(); err != nil {
		t.Fatal(err)
	}

	auth := map[string]string{"Authorization": "Bearer PROXY_MANAGED"}

	// 1. Auth required
	rec := antigravityCall(app, "GET", "/v1/models", nil, nil)
	if rec.Code != 401 {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}

	// 2. Browser Origin blocked
	rec = antigravityCall(app, "GET", "/v1/models", nil, map[string]string{
		"Authorization": "Bearer PROXY_MANAGED",
		"Origin":        "https://evil.example",
	})
	if rec.Code != 403 {
		t.Fatalf("expected 403 for Origin header, got %d", rec.Code)
	}

	// 3. Telemetry acknowledgment returns 200 {}
	rec = antigravityCall(app, "POST", "/v1beta:batchCreateLogs", []byte(`{"events":[]}`), auth)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "{}" {
		t.Fatalf("expected 200 {} for telemetry endpoint, got %d %s", rec.Code, rec.Body.String())
	}

	// 4. GET /models, /v1/models, /v1/v1/models all work
	for _, path := range []string{"/models", "/v1/models", "/v1/v1/models"} {
		rec = antigravityCall(app, "GET", path, nil, auth)
		var body object
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != 200 {
			t.Fatalf("GET %s status=%d", path, rec.Code)
		}
		data, _ := body["data"].([]any)
		if len(data) != 3 {
			t.Fatalf("GET %s expected 3 models, got %d", path, len(data))
		}
	}

	// 5. POST /chat/completions, /v1/chat/completions, /v1/v1/chat/completions route to chat completions
	jsonAuth := map[string]string{"Authorization": "Bearer PROXY_MANAGED", "Content-Type": "application/json"}
	for _, path := range []string{"/chat/completions", "/v1/chat/completions", "/v1/v1/chat/completions"} {
		payload := []byte(`{"model":"claude-sonnet-4.6","messages":[{"role":"user","content":"hi"}]}`)
		rec = antigravityCall(app, "POST", path, payload, jsonAuth)
		if rec.Code != 200 || seenPath != "/chat/completions" || seenModel != "claude-sonnet-4.6" {
			t.Fatalf("POST %s failed: status=%d path=%s model=%s body=%s", path, rec.Code, seenPath, seenModel, rec.Body.String())
		}
	}

	// 6. Responses-only model translates transparently
	payload := []byte(`{"model":"gpt-5.3-codex","messages":[{"role":"user","content":"hi"}]}`)
	rec = antigravityCall(app, "POST", "/v1/chat/completions", payload, jsonAuth)
	var translated object
	_ = json.Unmarshal(rec.Body.Bytes(), &translated)
	choices, _ := translated["choices"].([]any)
	var content string
	if len(choices) > 0 {
		content = str(obj(obj(choices[0])["message"])["content"])
	}
	if rec.Code != 200 || !strings.HasSuffix(seenPath, "/responses") || content != "from-responses" {
		t.Fatalf("expected /responses translation, got status=%d path=%s content=%q body=%#v", rec.Code, seenPath, content, translated)
	}
}

func TestAntigravityCatalogCapsAt32Models(t *testing.T) {
	many := make([]object, 0, 40)
	for i := 0; i < 40; i++ {
		many = append(many, object{
			"id":                  fmt.Sprintf("model-%02d", i),
			"name":                fmt.Sprintf("Model %02d", i),
			"supported_endpoints": []any{"/chat/completions"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true},
			},
		})
	}
	app, _ := antigravityTestApp(t, many, nil)
	models, err := app.antigravityCatalog(app.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != antigravityMaxModels {
		t.Fatalf("expected catalog capped at %d, got %d", antigravityMaxModels, len(models))
	}
}
