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
	if len(list) != 6 || str(modelsCfg["defaultModelId"]) != "gpt-5.4@medium" {
		t.Fatalf("unexpected models config: %#v", modelsCfg)
	}
	// Verify maxOutputTokens < maxTokens clamping on gpt-5.3-codex (where both were 200000).
	for _, item := range list {
		m := obj(item)
		if strings.HasPrefix(str(m["modelId"]), "gpt-5.3-codex@") {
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
		if len(data) != 6 {
			t.Fatalf("GET %s expected 6 model choices, got %d", path, len(data))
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

func TestAntigravityReasoningChoicesMatchConfigAndDiscovery(t *testing.T) {
	models := antigravityModels()
	obj(nested(models[0], "capabilities", "supports"))["reasoning_effort"] =
		[]any{"none", "minimal", "low", "medium", "high", "xhigh", "max", "HIGH", "unknown"}
	app, _ := antigravityTestApp(t, models, nil)
	if err := app.toggleAntigravity(); err != nil {
		t.Fatal(err)
	}
	rec := antigravityCall(app, "GET", "/models", nil, map[string]string{"Authorization": "Bearer PROXY_MANAGED"})
	var catalog object
	if err := json.Unmarshal(rec.Body.Bytes(), &catalog); err != nil || rec.Code != 200 {
		t.Fatalf("model discovery: status=%d body=%s error=%v", rec.Code, rec.Body.String(), err)
	}
	list := arr(catalog["data"])
	if len(list) != 8 {
		t.Fatalf("expected 5 grouped gpt-5.4, 2 grouped gpt-5.3-codex, and 1 base claude-sonnet-4.6 choices, got %d", len(list))
	}
	discovered := map[string]string{}
	for _, item := range list {
		model := obj(item)
		id := str(model["id"])
		if _, exists := discovered[id]; exists {
			t.Fatalf("duplicate choice %q", id)
		}
		discovered[id] = str(model["name"])
	}
	for _, target := range app.antigravityTargets() {
		doc, err := app.readAntigravityConfig(target.path)
		if err != nil {
			t.Fatal(err)
		}
		config := obj(doc.root["models"])
		entries := arr(config["list"])
		if len(entries) != len(list) || config["defaultModelId"] != "gpt-5.4@medium" {
			t.Fatalf("config and discovery differ: %#v", config)
		}
		for _, item := range entries {
			entry := obj(item)
			id := str(entry["modelId"])
			if discovered[id] == "" || discovered[id] != entry["displayName"] {
				t.Fatalf("config choice not in discovery: %#v", entry)
			}
			if strings.HasPrefix(id, "gpt-5.4@") {
				if entry["supportsImages"] != true || number(entry["maxTokens"]) != 272000 ||
					number(entry["maxOutputTokens"]) != 128000 || entry["supportsThinking"] != true {
					t.Fatalf("reasoning choice lost model capabilities: %#v", entry)
				}
			}
			if id == "claude-sonnet-4.6" && entry["supportsThinking"] != false {
				t.Fatalf("non-thinking model should not advertise supportsThinking: %#v", entry)
			}
		}
	}
	for effort, label := range map[string]string{
		"low": "Low", "medium": "Medium", "high": "High", "xhigh": "XHigh", "max": "Max",
	} {
		if discovered["gpt-5.4@"+effort] != "GPT-5.4 ("+label+")" {
			t.Fatalf("missing labeled reasoning choice %q", effort)
		}
	}
	for _, omitted := range []string{"gpt-5.4", "gpt-5.4@none", "gpt-5.4@minimal"} {
		if _, exists := discovered[omitted]; exists {
			t.Fatalf("ungroupable choice %q should be omitted", omitted)
		}
	}
}

func TestAntigravityReasoningSelectionReachesUpstream(t *testing.T) {
	for _, endpoint := range []string{"/chat/completions", "/responses"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", endpoint, stream), func(t *testing.T) {
				var seen object
				model := antigravityModels()[0]
				model["supported_endpoints"] = []any{endpoint}
				obj(nested(model, "capabilities", "supports"))["reasoning_effort"] =
					[]any{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
				app, _ := antigravityTestApp(t, []object{model}, func(r *http.Request) (*http.Response, error) {
					var err error
					seen, err = readObject(r.Body, 1<<20)
					if err != nil {
						t.Fatal(err)
					}
					if !strings.HasSuffix(r.URL.Path, endpoint) {
						t.Fatalf("incorrect upstream endpoint %q", r.URL.Path)
					}
					if seen["stream"] == true {
						payload := "data: {\"choices\":[{\"delta\":{\"content\":\"pong\"}}]}\n\ndata: [DONE]\n\n"
						if endpoint == "/responses" {
							payload = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"pong\"}\n\n" +
								"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n"
						}
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
							Body: io.NopCloser(strings.NewReader(payload))}, nil
					}
					if endpoint == "/responses" {
						return response(200, object{"id": "resp_1", "status": "completed", "output": []any{
							object{"type": "message", "content": []any{object{"type": "output_text", "text": "pong"}}},
						}}), nil
					}
					return response(200, object{"choices": []any{object{"message": object{"role": "assistant", "content": "pong"}, "finish_reason": "stop"}}}), nil
				})
				app.state.Antigravity = true
				auth := map[string]string{"Authorization": "Bearer PROXY_MANAGED"}
				for _, effort := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
					for _, modelID := range []string{"gpt-5.4@" + effort, "gpt-5.4%40" + effort, "modelbridge/gpt-5.4/reasoning/" + effort} {
						body := object{
							"model": modelID, "stream": stream, "reasoning_effort": "low",
							"generationConfig": object{"thinkingConfig": object{"thinkingBudget": 1024, "includeThoughts": true}},
							"thinking":         object{"type": "enabled", "budget_tokens": 2048},
							"messages":         []any{object{"role": "user", "content": "hi"}},
						}
						rec := antigravityCall(app, "POST", "/v1/chat/completions", jsonBytes(body), auth)
						if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pong") {
							t.Fatalf("model %q effort %q: status=%d body=%s", modelID, effort, rec.Code, rec.Body.String())
						}
						got := str(seen["reasoning_effort"])
						if endpoint == "/responses" {
							got = str(nested(seen, "reasoning", "effort"))
						}
						if seen["model"] != "gpt-5.4" || got != effort || seen["stream"] != stream {
							t.Fatalf("selected model or effort changed for %q: %#v", modelID, seen)
						}
						if endpoint == "/chat/completions" {
							if nested(seen, "generationConfig", "thinkingConfig", "thinkingBudget") != nil {
								t.Fatalf("expected thinkingBudget stripped, got %#v", seen["generationConfig"])
							}
							if nested(seen, "thinking", "budget_tokens") != nil {
								t.Fatalf("expected thinking.budget_tokens stripped, got %#v", seen["thinking"])
							}
						}
					}
				}
				for _, id := range []string{"gpt-5.4", "modelbridge/gpt-5.4"} {
					rec := antigravityCall(app, "POST", "/chat/completions", jsonBytes(object{
						"model": id, "messages": []any{object{"role": "user", "content": "hi"}},
					}), auth)
					if rec.Code != 200 || seen["reasoning_effort"] != nil || seen["reasoning"] != nil {
						t.Fatalf("base model default behavior changed: status=%d upstream=%#v", rec.Code, seen)
					}
				}
				seen = nil
				for _, id := range []string{"gpt-5.4@ultra", "missing@high", "modelbridge/gpt-5.4/reasoning/ultra"} {
					rec := antigravityCall(app, "POST", "/chat/completions", jsonBytes(object{"model": id}), auth)
					if rec.Code != 400 || seen != nil || !strings.Contains(rec.Body.String(), "unavailable") {
						t.Fatalf("unsupported selection was not rejected: status=%d upstream=%#v", rec.Code, seen)
					}
				}
			})
		}
	}
}

func TestAntigravityReasoningUpgradePreservesOriginalConfig(t *testing.T) {
	app, _ := antigravityTestApp(t, antigravityModels(), nil)
	target := app.antigravityTargets()[0]
	original := object{"models": object{"list": []any{object{"modelId": "user-model"}}}, "theme": "dark"}
	if err := writeJSON(target.path, original); err != nil {
		t.Fatal(err)
	}
	legacy := object{"defaultModelId": "gpt-5.4", "list": []any{object{"modelId": "gpt-5.4", "supportsThinking": true}}}
	if err := app.syncAntigravityConfig(legacy); err != nil {
		t.Fatal(err)
	}
	if err := app.injectAntigravity(); err != nil {
		t.Fatal(err)
	}
	doc, err := app.readAntigravityConfig(target.path)
	if err != nil || len(arr(nested(doc.root, "models", "list"))) != 6 || doc.root["theme"] != "dark" {
		t.Fatalf("managed config did not upgrade: %#v error=%v", doc.root, err)
	}
	if err := app.restoreAntigravity(); err != nil {
		t.Fatal(err)
	}
	doc, err = app.readAntigravityConfig(target.path)
	if err != nil || !bytes.Equal(jsonBytes(doc.root), jsonBytes(original)) {
		t.Fatalf("upgrade lost original config: %#v error=%v", doc.root, err)
	}
}

func TestAntigravityPlaceholderLimitPreservesAllFamilies(t *testing.T) {
	makeModel := func(id, name, vendor string, levels ...any) object {
		return object{
			"id":                  id,
			"name":                name,
			"vendor":              vendor,
			"supported_endpoints": []any{"/chat/completions"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "reasoning_effort": levels},
			},
		}
	}
	five := []any{"low", "medium", "high", "xhigh", "max"}
	four := []any{"low", "medium", "high", "xhigh"}
	models := []object{
		makeModel("gpt-6.2-astra", "GPT-6.2 Astra", "OpenAI", five...),
		makeModel("gpt-6.2-sol", "GPT-6.2 Sol", "OpenAI", five...),
		makeModel("gpt-6.1-sol", "GPT-6.1 Sol", "OpenAI", five...),
		makeModel("gpt-6.1-terra", "GPT-6.1 Terra", "OpenAI", five...),
		makeModel("gpt-6-astra", "GPT-6 Astra", "OpenAI", five...),
		makeModel("gpt-6-sol", "GPT-6 Sol", "OpenAI", five...),
		makeModel("gpt-6-luna", "GPT-6 Luna", "OpenAI", five...),
		makeModel("gpt-5.6-sol", "GPT-5.6 Sol", "OpenAI", five...),
		makeModel("gpt-5.6-luna", "GPT-5.6 Luna", "OpenAI", five...),
		makeModel("gpt-5.3-codex", "GPT-5.3-Codex", "OpenAI", four...),
		makeModel("grok-4.7", "Grok 4.7", "xAI", four...),
		makeModel("grok-4.6", "Grok 4.6", "xAI", four...),
		makeModel("gemini-4-neon", "Gemini 4 Neon", "Google", four...),
		makeModel("mai-code-2", "MAI Code 2", "Microsoft", five...),
		makeModel("mai-code-2-flash", "MAI Code 2 Flash", "Microsoft", five...),
		makeModel("mai-code-1.1-flash", "MAI-Code-1.1-Flash", "Microsoft", "low", "medium", "high"),
	}

	app, _ := antigravityTestApp(t, models, nil)
	cfg := app.antigravityModelsConfig(models)
	entries := arr(cfg["list"])
	if len(entries) != antigravityMaxModels {
		t.Fatalf("expected exactly %d total entries within placeholder limit, got %d", antigravityMaxModels, len(entries))
	}
	if cfg["defaultModelId"] != "gemini-4-neon@medium" {
		t.Fatalf("expected defaultModelId to be gemini-4-neon medium, got %#v", cfg["defaultModelId"])
	}
	var distinctOrder []string
	seenBase := map[string]bool{}
	seenIDs := map[string]bool{}
	geminiLevels := 0
	for _, item := range entries {
		id := str(obj(item)["modelId"])
		seenIDs[id] = true
		base := id
		if b, _, ok := strings.Cut(id, "@"); ok {
			base = b
		}
		if !seenBase[base] {
			seenBase[base] = true
			distinctOrder = append(distinctOrder, base)
		}
		if strings.HasPrefix(id, "gemini-4-neon@") {
			geminiLevels++
		}
	}
	wantPrefix := []string{"gemini-4-neon", "grok-4.7", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6-luna"}
	for i, want := range wantPrefix {
		if i >= len(distinctOrder) || distinctOrder[i] != want {
			t.Fatalf("display order mismatch at %d: want %q, got %v", i, want, distinctOrder)
		}
	}
	if geminiLevels != 4 {
		t.Fatalf("expected all 4 Gemini 4 Neon reasoning levels, got %d", geminiLevels)
	}
	for _, model := range models {
		id := str(model["id"])
		if !seenBase[id] {
			t.Fatalf("model %q was dropped by placeholder limit", id)
		}
	}
}

func TestAntigravityNormalizesToolSchemas(t *testing.T) {
	var seen object
	models := antigravityModels()
	app, _ := antigravityTestApp(t, models, func(r *http.Request) (*http.Response, error) {
		var err error
		seen, err = readObject(r.Body, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return response(200, object{
			"id": "chatcmpl-1", "object": "chat.completion", "model": "gpt-5.4",
			"choices": []any{object{"index": 0, "message": object{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
		}), nil
	})
	app.state.Antigravity = true
	auth := map[string]string{"Authorization": "Bearer PROXY_MANAGED"}
	payload := object{
		"model":    "gpt-5.4@medium",
		"messages": []any{object{"role": "user", "content": "hi"}},
		"tools": []any{
			object{"type": "function", "function": object{"name": "empty_params", "parameters": object{}}},
			object{"type": "function", "function": object{"name": "obj_only", "parameters": object{"type": "object"}}},
			object{"type": "function", "function": object{"name": "null_props", "parameters": object{"type": "OBJECT", "properties": nil}}},
			object{"type": "function", "function": object{
				"name": "nested_arr",
				"parameters": object{
					"type": "OBJECT",
					"properties": object{
						"items_list": object{"type": "ARRAY"},
					},
				},
			}},
		},
	}
	rec := antigravityCall(app, "POST", "/v1/chat/completions", jsonBytes(payload), auth)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	tools := arr(seen["tools"])
	if len(tools) != 4 {
		t.Fatalf("expected 4 tools, got %d", len(tools))
	}
	for i := 0; i < 3; i++ {
		params := obj(nested(tools[i], "function", "parameters"))
		if str(params["type"]) != "object" || obj(params["properties"]) == nil {
			t.Fatalf("tool %d parameters not normalized: %#v", i, params)
		}
	}
	arrProp := obj(nested(tools[3], "function", "parameters", "properties", "items_list"))
	if str(arrProp["type"]) != "array" || obj(arrProp["items"]) == nil {
		t.Fatalf("nested array schema not normalized: %#v", arrProp)
	}
}

