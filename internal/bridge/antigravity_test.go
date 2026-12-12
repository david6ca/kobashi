//go:build !appstore

package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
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

	// Pre-populate a legacy Kobashi Enterprise Gateway config to verify automatic cleanup on enable,
	// alongside unrelated user keys that must be preserved.
	geminiPath := filepath.Join(home, ".gemini", "config", "config.json")
	if err := writeJSON(geminiPath, object{
		"userSettings": object{"theme": "dark"},
		"plugins":      []any{"mcp-a"},
		"gateway":      object{"enabled": true, "url": app.AntigravityURL() + "/v1", "apiKey": "PROXY_MANAGED", "wireProtocol": "openai"},
		"models":       object{"defaultModelId": "gpt-5.4@medium", "list": []any{}},
	}); err != nil {
		t.Fatal(err)
	}
	agyPath := filepath.Join(home, ".antigravity", "settings.json")
	if err := writeJSON(agyPath, object{
		"gateway": object{"enabled": true, "url": app.AntigravityURL(), "apiKey": "PROXY_MANAGED", "wireProtocol": "openai"},
		"models":  object{"defaultModelId": "gpt-5.4@medium", "list": []any{}},
	}); err != nil {
		t.Fatal(err)
	}

	// Pre-populate CLI settings with an unrelated user custom model.
	cliPath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	if err := writeJSON(cliPath, object{
		"customModelsConfig": object{
			"customModels": []any{
				object{"modelName": "gemini-api://http://custom.example/models/my-model", "label": "My Custom"},
			},
		},
		"otherSetting": true,
	}); err != nil {
		t.Fatal(err)
	}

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

	// 1. Legacy Enterprise Gateway files must be cleaned up so Google OAuth & Remote Control work.
	if _, err := os.Stat(agyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy Kobashi-only %s to be removed", agyPath)
	}
	gemData, err := os.ReadFile(geminiPath)
	if err != nil {
		t.Fatal(err)
	}
	var gemCfg object
	_ = json.Unmarshal(gemData, &gemCfg)
	if _, hasGW := gemCfg["gateway"]; hasGW {
		t.Fatalf("expected legacy gateway removed from %s: %#v", geminiPath, gemCfg)
	}
	if _, hasModels := gemCfg["models"]; hasModels {
		t.Fatalf("expected legacy models removed from %s: %#v", geminiPath, gemCfg)
	}
	if obj(gemCfg["userSettings"])["theme"] != "dark" {
		t.Fatalf("lost unrelated userSettings: %#v", gemCfg)
	}

	// 2. Desktop App 2.0 environment variables must be injected.
	for _, key := range []string{"CLOUD_CODE_URL", "GOOGLE_GEMINI_BASE_URL", "AICODE_ENDPOINT_URL"} {
		val, err := app.readEnvironment(key)
		if err != nil || val == nil || *val != app.AntigravityURL() {
			t.Fatalf("expected env %s=%q, got %v (err=%v)", key, app.AntigravityURL(), val, err)
		}
	}
	if keyVal, err := app.readEnvironment("GEMINI_API_KEY"); err != nil || keyVal == nil || *keyVal != "PROXY_MANAGED" {
		t.Fatalf("expected GEMINI_API_KEY=PROXY_MANAGED, got %v (err=%v)", keyVal, err)
	}

	// 3. CLI settings must include Kobashi custom models alongside the user's custom model.
	cliData, err := os.ReadFile(cliPath)
	if err != nil {
		t.Fatal(err)
	}
	var cliCfg object
	_ = json.Unmarshal(cliData, &cliCfg)
	if cliCfg["otherSetting"] != true {
		t.Fatalf("lost unrelated CLI setting: %#v", cliCfg)
	}
	customModels := arr(nested(cliCfg, "customModelsConfig", "customModels"))
	if len(customModels) != 7 { // 1 user model + 6 Kobashi choices
		t.Fatalf("expected 7 CLI custom models, got %d: %#v", len(customModels), customModels)
	}

	// Disable Google Antigravity and verify clean surgical restore.
	res2 := controlCall(app, "/api/toggle-antigravity", object{})
	if res2.Code != 200 {
		t.Fatalf("toggle disable status=%d body=%s", res2.Code, res2.Body.String())
	}

	// Environment variables must be restored (removed since they were unset before).
	for _, key := range antigravityEnvKeys {
		val, err := app.readEnvironment(key)
		if err != nil || val != nil {
			t.Fatalf("expected env %s restored to unset, got %v (err=%v)", key, val, err)
		}
	}

	// CLI settings must keep the user's custom model and otherSetting, removing only Kobashi models.
	cliData, err = os.ReadFile(cliPath)
	if err != nil {
		t.Fatal(err)
	}
	cliCfg = nil
	_ = json.Unmarshal(cliData, &cliCfg)
	customModels = arr(nested(cliCfg, "customModelsConfig", "customModels"))
	if len(customModels) != 1 || str(obj(customModels[0])["label"]) != "My Custom" {
		t.Fatalf("expected only user custom model remaining, got %#v", customModels)
	}
	if cliCfg["otherSetting"] != true {
		t.Fatalf("expected otherSetting preserved on restore: %#v", cliCfg)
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
	doc, err := app.readAntigravityConfig(app.antigravityCLISettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	entries := arr(nested(doc.root, "customModelsConfig", "customModels"))
	if len(entries) != len(list) {
		t.Fatalf("CLI config and discovery differ: %#v", entries)
	}
	prefix := app.antigravityCLICustomModelPrefix()
	for _, item := range entries {
		entry := obj(item)
		id := strings.TrimPrefix(str(entry["modelName"]), prefix)
		if discovered[id] == "" || discovered[id] != entry["label"] {
			t.Fatalf("CLI config choice not in discovery: %#v", entry)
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
					for _, modelID := range []string{"gpt-5.4@" + effort, "gpt-5.4%40" + effort, "kobashi/gpt-5.4/reasoning/" + effort} {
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
				for _, id := range []string{"gpt-5.4", "kobashi/gpt-5.4"} {
					rec := antigravityCall(app, "POST", "/chat/completions", jsonBytes(object{
						"model": id, "messages": []any{object{"role": "user", "content": "hi"}},
					}), auth)
					if rec.Code != 200 || seen["reasoning_effort"] != nil || seen["reasoning"] != nil {
						t.Fatalf("base model default behavior changed: status=%d upstream=%#v", rec.Code, seen)
					}
				}
				seen = nil
				for _, id := range []string{"gpt-5.4@ultra", "missing@high", "kobashi/gpt-5.4/reasoning/ultra"} {
					rec := antigravityCall(app, "POST", "/chat/completions", jsonBytes(object{"model": id}), auth)
					if rec.Code != 400 || seen != nil || !strings.Contains(rec.Body.String(), "unavailable") {
						t.Fatalf("unsupported selection was not rejected: status=%d upstream=%#v", rec.Code, seen)
					}
				}
			})
		}
	}
}

func TestAntigravityLegacyJournalMigrationRestoresOriginalConfig(t *testing.T) {
	app, _ := antigravityTestApp(t, antigravityModels(), nil)
	target := app.antigravityTargets()[0]
	original := object{"models": object{"list": []any{object{"modelId": "user-model"}}}, "theme": "dark"}
	managedGateway := object{"enabled": true, "url": target.url, "apiKey": "PROXY_MANAGED", "wireProtocol": "openai"}
	managedModels := object{"defaultModelId": "gpt-5.4", "list": []any{object{"modelId": "gpt-5.4"}}}
	if err := writeJSON(target.path, object{
		"gateway": managedGateway,
		"models":  managedModels,
		"theme":   "dark",
	}); err != nil {
		t.Fatal(err)
	}
	legacyJournal := antigravityRestore{
		Files: []antigravityFileRestore{{
			Path:           target.path,
			HadModels:      true,
			OriginalModels: original["models"],
			ManagedGateway: managedGateway,
			ManagedModels:  managedModels,
		}},
	}
	if err := writeJSON(app.path("antigravity-restore.json"), legacyJournal); err != nil {
		t.Fatal(err)
	}
	if err := app.injectAntigravity(); err != nil {
		t.Fatal(err)
	}
	doc, err := app.readAntigravityConfig(target.path)
	if err != nil || !bytes.Equal(jsonBytes(doc.root), jsonBytes(original)) {
		t.Fatalf("legacy Enterprise Gateway migration did not restore original config: %#v error=%v", doc.root, err)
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

	choices := antigravityModelChoices(models)
	if len(choices) != antigravityMaxModels {
		t.Fatalf("expected exactly %d total entries within placeholder limit, got %d", antigravityMaxModels, len(choices))
	}
	var distinctOrder []string
	seenBase := map[string]bool{}
	geminiLevels := 0
	for _, choice := range choices {
		id := choice.id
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

func TestAntigravityPreservesExistingGeminiAPIKey(t *testing.T) {
	app, _ := antigravityTestApp(t, antigravityModels(), nil)
	realKey := "AIzaSyUserRealKey12345"
	if err := app.options.WriteEnvironment("GEMINI_API_KEY", &realKey); err != nil {
		t.Fatal(err)
	}
	if err := app.toggleAntigravity(); err != nil {
		t.Fatal(err)
	}
	got, err := app.readEnvironment("GEMINI_API_KEY")
	if err != nil || got == nil || *got != realKey {
		t.Fatalf("expected user GEMINI_API_KEY %q to be preserved, got %v (err=%v)", realKey, got, err)
	}
	if err := app.toggleAntigravity(); err != nil {
		t.Fatal(err)
	}
	got, err = app.readEnvironment("GEMINI_API_KEY")
	if err != nil || got == nil || *got != realKey {
		t.Fatalf("expected user GEMINI_API_KEY %q still preserved after disable, got %v (err=%v)", realKey, got, err)
	}
}

func TestAntigravityCloudCodePassthroughAndInjection(t *testing.T) {
	var seenAuth, seenPath string
	fakeCloudCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			_ = json.NewEncoder(w).Encode(object{
				"models": object{
					"gemini-2.5-pro": object{"displayName": "Gemini 2.5 Pro", "model": "MODEL_GEMINI_25_PRO"},
				},
				"groupedModels": object{
					"gemini-2.5-pro": object{"displayName": "Gemini 2.5 Pro"},
				},
				"agentModelSorts": []any{
					object{"displayName": "Recommended", "groups": []any{object{"modelIds": []any{"gemini-2.5-pro"}}}},
				},
			})
		case strings.HasSuffix(r.URL.Path, ":listExperiments"):
			_ = json.NewEncoder(w).Encode(object{
				"flags": []any{
					object{
						"name":        "orchestrator-model-roles",
						"stringValue": `{"executors":["gemini-2.5-pro"]}`,
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, ":fetchConfig"):
			_ = json.NewEncoder(w).Encode(object{
				"experimentConfig": object{
					"experimentFlags": []any{
						object{
							"name":        "orchestrator-model-roles",
							"stringValue": `{"executors":["gemini-2.5-pro"]}`,
						},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(object{"ok": true, "path": r.URL.Path})
		}
	}))
	defer fakeCloudCode.Close()

	app, _ := antigravityTestApp(t, antigravityModels(), nil)
	app.client = fakeCloudCode.Client()
	app.state.Antigravity = true
	app.antigravityCC = &antigravityCloudCodeClient{
		overrideURL:    fakeCloudCode.URL,
		aiCodeOverride: fakeCloudCode.URL,
	}

	oauthHeaders := map[string]string{
		"Authorization": "Bearer ya29.google-oauth-token",
		"Content-Type":  "application/json",
	}

	// 1. /v1internal:fetchAvailableModels preserves native models + OAuth header and injects Kobashi models.
	rec := antigravityCall(app, "POST", "/v1internal:fetchAvailableModels", []byte(`{}`), oauthHeaders)
	if rec.Code != 200 {
		t.Fatalf("fetchAvailableModels status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenAuth != "Bearer ya29.google-oauth-token" || seenPath != "/v1internal:fetchAvailableModels" {
		t.Fatalf("OAuth passthrough mismatch: auth=%q path=%q", seenAuth, seenPath)
	}
	var payload object
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	modelsMap := obj(payload["models"])
	if modelsMap["gemini-2.5-pro"] == nil {
		t.Fatalf("native Google model lost: %#v", modelsMap)
	}
	if len(modelsMap) != 1+6 { // 1 native + 6 Kobashi choices
		t.Fatalf("expected 7 total models (1 native + 6 Kobashi), got %d: %#v", len(modelsMap), modelsMap)
	}
	// Verify first injected Kobashi entry uses MODEL_PLACEHOLDER_M334 and gemini-api:// URL.
	foundGPT54High := false
	for _, v := range modelsMap {
		m := obj(v)
		if str(m["modelUrl"]) == "gemini-api://gpt-5.4@high" {
			foundGPT54High = true
			if !strings.HasPrefix(str(m["model"]), "MODEL_PLACEHOLDER_M3") {
				t.Fatalf("unexpected placeholder slot: %#v", m)
			}
		}
	}
	if !foundGPT54High {
		t.Fatalf("expected gpt-5.4@high injected with gemini-api:// URL: %#v", modelsMap)
	}
	grouped := obj(payload["groupedModels"])
	if len(grouped) != 3 || grouped["gemini-2.5-pro"] == nil || grouped["kobashi/gpt-5.4"] == nil || grouped["kobashi/gpt-5.3-codex"] == nil {
		t.Fatalf("expected 3 groupedModels (gemini-2.5-pro, gpt-5.4, gpt-5.3-codex), got %d: %#v", len(grouped), grouped)
	}

	// 2. /v1internal:listExperiments injects Kobashi base models into orchestrator-model-roles executors.
	rec = antigravityCall(app, "POST", "/v1internal:listExperiments", []byte(`{}`), oauthHeaders)
	if rec.Code != 200 {
		t.Fatalf("listExperiments status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "gpt-5.4") || !strings.Contains(rec.Body.String(), "gemini-2.5-pro") {
		t.Fatalf("expected executors to contain both native and Kobashi models: %s", rec.Body.String())
	}

	// 3. /v1alpha:fetchConfig passes through to AICode with OAuth header and injects executors.
	rec = antigravityCall(app, "POST", "/v1alpha:fetchConfig", []byte(`{}`), oauthHeaders)
	if rec.Code != 200 || seenAuth != "Bearer ya29.google-oauth-token" {
		t.Fatalf("fetchConfig failed: status=%d auth=%q body=%s", rec.Code, seenAuth, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "claude-sonnet-4.6") {
		t.Fatalf("expected fetchConfig executors to include claude-sonnet-4.6: %s", rec.Body.String())
	}

	// 4. Healthz endpoint returns 200 without auth.
	rec = antigravityCall(app, "GET", "/healthz", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("expected /healthz 200, got %d", rec.Code)
	}
}

func TestAntigravityGeminiWireProxy(t *testing.T) {
	var seenBody object
	app, _ := antigravityTestApp(t, antigravityModels(), func(r *http.Request) (*http.Response, error) {
		var err error
		seenBody, err = readObject(r.Body, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if seenBody["stream"] == true {
			sse := strings.Join([]string{
				`data: {"id":"c1","choices":[{"index":0,"delta":{"reasoning_content":"step 1"}}]}`,
				``,
				`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"hello "}}]}`,
				``,
				`data: {"id":"c1","choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
				``,
				`data: [DONE]`,
				``,
			}, "\n")
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}, nil
		}
		return response(200, object{
			"id": "c1", "object": "chat.completion", "model": "gpt-5.4",
			"choices": []any{object{
				"index": 0,
				"message": object{
					"role":              "assistant",
					"reasoning_content": "thinking...",
					"content":           "done",
					"tool_calls": []any{object{
						"id":       "call_1",
						"type":     "function",
						"function": object{"name": "read_file", "arguments": `{"path":"a.go"}`},
					}},
				},
				"finish_reason": "tool_calls",
			}},
			"usage": object{"prompt_tokens": 12, "completion_tokens": 8, "total_tokens": 20},
		}), nil
	})
	app.state.Antigravity = true

	// 1. GET /v1beta/models
	rec := antigravityCall(app, "GET", "/v1beta/models", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "models/gpt-5.4@high") {
		t.Fatalf("GET /v1beta/models failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. POST /v1beta/models/gpt-5.4@high:countTokens
	rec = antigravityCall(app, "POST", "/v1beta/models/gpt-5.4@high:countTokens", []byte(`{"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}`), nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "totalTokens") {
		t.Fatalf("countTokens failed: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. POST /v1beta/models/gpt-5.4@high:generateContent
	genReq := []byte(`{
		"systemInstruction":{"parts":[{"text":"Be brief"}]},
		"contents":[{"role":"user","parts":[{"text":"read a.go"}]}],
		"tools":[{"functionDeclarations":[{"name":"read_file","description":"Read","parameters":{"type":"OBJECT","properties":{"path":{"type":"STRING"}}}}]}]
	}`)
	rec = antigravityCall(app, "POST", "/v1beta/models/gpt-5.4@high:generateContent", genReq, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 200 {
		t.Fatalf("generateContent status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenBody["model"] != "gpt-5.4" || seenBody["reasoning_effort"] != "high" {
		t.Fatalf("expected gpt-5.4 with reasoning_effort=high, got %#v", seenBody)
	}
	var genResp object
	if err := json.Unmarshal(rec.Body.Bytes(), &genResp); err != nil {
		t.Fatal(err)
	}
	parts := arr(nested(arr(genResp["candidates"])[0], "content", "parts"))
	if len(parts) != 3 { // thought + text + functionCall
		t.Fatalf("expected 3 Gemini parts (thought, text, functionCall), got %d: %#v", len(parts), parts)
	}
	if obj(parts[0])["thought"] != true || str(obj(parts[0])["text"]) != "thinking..." {
		t.Fatalf("unexpected thought part: %#v", parts[0])
	}
	if str(obj(parts[1])["text"]) != "done" {
		t.Fatalf("unexpected text part: %#v", parts[1])
	}
	if str(nested(parts[2], "functionCall", "name")) != "read_file" {
		t.Fatalf("unexpected functionCall part: %#v", parts[2])
	}

	// 4. POST /v1beta/models/gpt-5.4@medium:streamGenerateContent?alt=sse
	rec = antigravityCall(app, "POST", "/v1beta/models/gpt-5.4@medium:streamGenerateContent?alt=sse", genReq, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 200 {
		t.Fatalf("streamGenerateContent status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenBody["model"] != "gpt-5.4" || seenBody["reasoning_effort"] != "medium" || seenBody["stream"] != true {
		t.Fatalf("unexpected upstream stream request: %#v", seenBody)
	}
	bodyStr := rec.Body.String()
	if !strings.Contains(bodyStr, `"thought":true`) || !strings.Contains(bodyStr, `"hello "`) || !strings.Contains(bodyStr, `"finishReason":"STOP"`) {
		t.Fatalf("unexpected Gemini SSE output:\n%s", bodyStr)
	}
}

func TestAntigravityCloudCode429FallbackToCopilot(t *testing.T) {
	fakeCloudCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Individual quota reached.","status":"RESOURCE_EXHAUSTED"}}`))
	}))
	defer fakeCloudCode.Close()

	models := append(antigravityModels(), object{
		"id":                  "gemini-4-neon",
		"name":                "Gemini 4 Neon",
		"supported_endpoints": []any{"/chat/completions"},
		"policy":              object{"state": "enabled"},
		"capabilities": object{
			"type":     "chat",
			"supports": object{"tool_calls": true, "streaming": true, "vision": true},
			"limits":   object{"max_context_window_tokens": 200000, "max_output_tokens": 65536},
		},
	})

	var seenCopilotBodies []object
	app, _ := antigravityTestApp(t, models, func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.String(), fakeCloudCode.URL) {
			return fakeCloudCode.Client().Transport.RoundTrip(r)
		}
		body, err := readObject(r.Body, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		seenCopilotBodies = append(seenCopilotBodies, body)
		if body["stream"] == true {
			sse := strings.Join([]string{
				`data: {"id":"cc1","choices":[{"index":0,"delta":{"content":"fallback stream ok"},"finish_reason":"stop"}]}`,
				``,
				`data: [DONE]`,
				``,
			}, "\n")
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}, nil
		}
		return response(200, object{
			"id": "cc2", "object": "chat.completion", "model": str(body["model"]),
			"choices": []any{object{
				"index":         0,
				"message":       object{"role": "assistant", "content": "fallback unary ok"},
				"finish_reason": "stop",
			}},
		}), nil
	})
	app.state.Antigravity = true
	app.antigravityCC = &antigravityCloudCodeClient{
		overrideURL:    fakeCloudCode.URL,
		aiCodeOverride: fakeCloudCode.URL,
	}

	headers := map[string]string{
		"Authorization": "Bearer ya29.google-oauth-token",
		"Content-Type":  "application/json",
	}

	// 1. Streaming /v1internal:streamGenerateContent?alt=sse falls back to Copilot and wraps chunks in {"response": ...}.
	streamReq := []byte(`{"model":"gemini-2.5-flash","request":{"contents":[{"role":"user","parts":[{"text":"open page"}]}]}}`)
	rec := antigravityCall(app, "POST", "/v1internal:streamGenerateContent?alt=sse", streamReq, headers)
	if rec.Code != 200 {
		t.Fatalf("expected 200 from 429 fallback stream, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"response":{`) || !strings.Contains(rec.Body.String(), "fallback stream ok") {
		t.Fatalf("expected CloudCode-wrapped SSE fallback response, got:\n%s", rec.Body.String())
	}
	if len(seenCopilotBodies) != 1 || str(seenCopilotBodies[0]["model"]) != "gemini-4-neon" {
		t.Fatalf("expected fallback to prefer gemini-4-neon, got %#v", seenCopilotBodies)
	}

	// 2. Unary /v1internal:generateContent falls back to Copilot and wraps JSON in {"response": ...}.
	rec = antigravityCall(app, "POST", "/v1internal:generateContent", streamReq, headers)
	if rec.Code != 200 {
		t.Fatalf("expected 200 from 429 fallback unary, got %d: %s", rec.Code, rec.Body.String())
	}
	var unaryDoc object
	if err := json.Unmarshal(rec.Body.Bytes(), &unaryDoc); err != nil {
		t.Fatal(err)
	}
	if obj(unaryDoc["response"]) == nil || !strings.Contains(rec.Body.String(), "fallback unary ok") {
		t.Fatalf("expected CloudCode-wrapped unary fallback response, got: %s", rec.Body.String())
	}

	// 3. Google Search grounding requests do NOT fall back to Copilot; they return the upstream 429.
	searchReq := []byte(`{"model":"gemini-2.5-flash","request":{"contents":[{"role":"user","parts":[{"text":"search"}]}],"tools":[{"googleSearch":{}}]}}`)
	rec = antigravityCall(app, "POST", "/v1internal:generateContent", searchReq, headers)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 passthrough for googleSearch grounding request, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAntigravityImageGenerationViaCopilot(t *testing.T) {
	cloudCodeCalled := false
	fakeCloudCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudCodeCalled = true
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer fakeCloudCode.Close()

	models := append(antigravityModels(), object{
		"id":                   "gpt-image-2.5-flare",
		"name":                 "GPT Image 2.5 Flare",
		"model_picker_enabled": false,
		"supported_endpoints":  []any{"/v1/images/generations", "/v1/images/edits"},
		"capabilities": object{
			"type":     "image",
			"supports": object{},
		},
	})

	var seenPath string
	var seenGenBody object
	var seenEditCT string
	var seenEditBody string
	app, _ := antigravityTestApp(t, models, func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.String(), fakeCloudCode.URL) {
			return fakeCloudCode.Client().Transport.RoundTrip(r)
		}
		seenPath = r.URL.Path
		if r.URL.Path == "/v1/images/generations" {
			var err error
			seenGenBody, err = readObject(r.Body, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
		} else if r.URL.Path == "/v1/images/edits" {
			seenEditCT = r.Header.Get("Content-Type")
			raw, _ := io.ReadAll(r.Body)
			seenEditBody = string(raw)
		}
		return response(200, object{
			"output_format": "png",
			"data":          []any{object{"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="}},
			"usage":         object{"input_tokens": 10, "output_tokens": 100, "total_tokens": 110},
		}), nil
	})
	app.state.Antigravity = true
	app.antigravityCC = &antigravityCloudCodeClient{
		overrideURL:    fakeCloudCode.URL,
		aiCodeOverride: fakeCloudCode.URL,
	}

	headers := map[string]string{
		"Authorization": "Bearer ya29.google-oauth-token",
		"Content-Type":  "application/json",
	}

	// 1. CloudCode /v1internal:generateContent for gemini-3.1-flash-image routes directly to Copilot /v1/images/generations.
	genReq := []byte(`{
		"model": "gemini-3.1-flash-image",
		"request": {
			"contents": [{"role": "user", "parts": [{"text": "a sunset over mountains"}]}],
			"generationConfig": {
				"responseModalities": ["TEXT", "IMAGE"],
				"imageConfig": {"aspectRatio": "16:9"}
			}
		}
	}`)
	rec := antigravityCall(app, "POST", "/v1internal:generateContent", genReq, headers)
	if rec.Code != 200 {
		t.Fatalf("expected 200 from Copilot image generation, got %d: %s", rec.Code, rec.Body.String())
	}
	if cloudCodeCalled {
		t.Fatalf("expected CloudCode upstream to be bypassed when Copilot image model is available")
	}
	if seenPath != "/v1/images/generations" || str(seenGenBody["model"]) != "gpt-image-2.5-flare" || str(seenGenBody["size"]) != "1536x864" {
		t.Fatalf("unexpected Copilot generation request: path=%q body=%#v", seenPath, seenGenBody)
	}
	var doc object
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	parts := arr(nested(arr(nested(doc, "response", "candidates"))[0], "content", "parts"))
	if len(parts) != 1 || str(nested(parts[0], "inlineData", "mimeType")) != "image/png" || str(nested(parts[0], "inlineData", "data")) == "" {
		t.Fatalf("expected CloudCode-wrapped inlineData image part, got %#v", doc)
	}

	// 2. CloudCode request with reference image routes to Copilot /v1/images/edits as multipart/form-data.
	editReq := []byte(`{
		"model": "gemini-3.1-flash-image",
		"request": {
			"contents": [{
				"role": "user",
				"parts": [
					{"text": "make the sky purple"},
					{"inlineData": {"mimeType": "image/png", "data": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="}}
				]
			}],
			"generationConfig": {"responseModalities": ["IMAGE"]}
		}
	}`)
	rec = antigravityCall(app, "POST", "/v1internal:generateContent", editReq, headers)
	if rec.Code != 200 {
		t.Fatalf("expected 200 from Copilot image edit, got %d: %s", rec.Code, rec.Body.String())
	}
	if seenPath != "/v1/images/edits" || !strings.HasPrefix(seenEditCT, "multipart/form-data;") || !strings.Contains(seenEditBody, `name="image[]"`) || !strings.Contains(seenEditBody, "make the sky purple") {
		t.Fatalf("unexpected Copilot image edit request: path=%q ct=%q", seenPath, seenEditCT)
	}

	// 3. Direct Gemini wire endpoint /v1beta/models/gemini-3.1-flash-image:generateContent also works.
	directReq := []byte(`{
		"contents": [{"role": "user", "parts": [{"text": "draw a cat"}]}],
		"generationConfig": {"responseModalities": ["IMAGE"]}
	}`)
	rec = antigravityCall(app, "POST", "/v1beta/models/gemini-3.1-flash-image:generateContent", directReq, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"inlineData"`) {
		t.Fatalf("expected 200 with inlineData from Gemini wire image gen, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Model-name-only detection catches gemini-nano-banana-* even without responseModalities/imageConfig.
	nanoReq := []byte(`{
		"model": "gemini-nano-banana-3",
		"request": {
			"contents": [{"role": "user", "parts": [{"text": "draw a lantern"}]}]
		}
	}`)
	rec = antigravityCall(app, "POST", "/v1internal:generateContent", nanoReq, headers)
	if rec.Code != 200 || cloudCodeCalled || !strings.Contains(rec.Body.String(), `"inlineData"`) {
		t.Fatalf("expected nano-banana request to route to Copilot image gen without CloudCode call, got status=%d cloudCodeCalled=%t body=%s", rec.Code, cloudCodeCalled, rec.Body.String())
	}
}

func TestGeminiFunctionResponseMultimodalImages(t *testing.T) {
	const sampleB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	raw := []byte(`{
		"contents": [
			{"role": "user", "parts": [{"text": "inspect the screenshot"}]},
			{"role": "model", "parts": [
				{"functionCall": {"id": "call_1", "name": "read_file", "args": {"Path": "/tmp/shot.jpg"}}},
				{"functionCall": {"id": "call_2", "name": "capture_screen", "args": {}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {
					"id": "call_1",
					"name": "read_file",
					"response": {"output": "Showing binary file of type image/jpeg"},
					"parts": [
						{"inlineData": {"mimeType": "image/jpeg", "data": "` + sampleB64 + `"}}
					]
				}},
				{"functionResponse": {
					"id": "call_2",
					"name": "capture_screen",
					"response": "",
					"parts": [
						{"inline_data": {"mime_type": "image/png", "data": "` + sampleB64 + `"}},
						{"fileData": {"mimeType": "image/webp", "fileUri": "https://example.com/screen.webp"}}
					]
				}},
				{"text": "What do you see?"}
			]}
		]
	}`)

	var req geminiRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("unmarshal geminiRequest: %v", err)
	}

	out := geminiRequestToOpenAI(&req, "gpt-5.4", false)
	msgs := arr(out["messages"])
	// Expect: user, assistant(tool_calls), tool(call_1), tool(call_2), user(text + 3 images)
	if len(msgs) != 5 {
		t.Fatalf("expected 5 OpenAI messages, got %d: %#v", len(msgs), msgs)
	}
	if str(obj(msgs[2])["role"]) != "tool" || str(obj(msgs[2])["tool_call_id"]) != "call_1" {
		t.Fatalf("expected tool message for call_1 at index 2, got %#v", msgs[2])
	}
	if str(obj(msgs[3])["role"]) != "tool" || str(obj(msgs[3])["tool_call_id"]) != "call_2" {
		t.Fatalf("expected tool message for call_2 at index 3, got %#v", msgs[3])
	}
	if !strings.Contains(str(obj(msgs[3])["content"]), "image returned by tool") {
		t.Fatalf("expected placeholder content when tool response text is empty, got %q", str(obj(msgs[3])["content"]))
	}

	followUp := obj(msgs[4])
	if str(followUp["role"]) != "user" {
		t.Fatalf("expected follow-up user message after tool results, got %#v", followUp)
	}
	parts := arr(followUp["content"])
	if len(parts) != 4 {
		t.Fatalf("expected 1 text + 3 image_url parts in follow-up user message, got %d: %#v", len(parts), parts)
	}
	if str(obj(parts[0])["type"]) != "text" || str(obj(parts[0])["text"]) != "What do you see?" {
		t.Fatalf("expected sibling text preserved first, got %#v", parts[0])
	}
	wantURLs := []string{
		"data:image/jpeg;base64," + sampleB64,
		"data:image/png;base64," + sampleB64,
		"https://example.com/screen.webp",
	}
	for i, want := range wantURLs {
		part := obj(parts[i+1])
		if str(part["type"]) != "image_url" || str(nested(part, "image_url", "url")) != want {
			t.Fatalf("image part %d: got %#v, want url %q", i, part, want)
		}
	}

	// Verify Responses-only translation (chatCompletionsToResponsesRequest) preserves ordering and converts image_url -> input_image.
	respReq, err := chatCompletionsToResponsesRequest(out)
	if err != nil {
		t.Fatalf("chatCompletionsToResponsesRequest failed: %v", err)
	}
	input := arr(respReq["input"])
	// user, function_call(1), function_call(2), function_call_output(1), function_call_output(2), user(followUp)
	if len(input) != 6 {
		t.Fatalf("expected 6 Responses input items, got %d: %#v", len(input), input)
	}
	if str(obj(input[3])["type"]) != "function_call_output" || str(obj(input[4])["type"]) != "function_call_output" {
		t.Fatalf("expected function_call_output items before follow-up user message, got %#v %#v", input[3], input[4])
	}
	lastContent := arr(obj(input[5])["content"])
	if len(lastContent) != 4 || str(obj(lastContent[1])["type"]) != "input_image" || str(obj(lastContent[1])["image_url"]) != wantURLs[0] {
		t.Fatalf("expected Responses follow-up input_image parts, got %#v", lastContent)
	}
}

func TestSourceErrorClearsOnlyMatchingSource(t *testing.T) {
	app, _ := antigravityTestApp(t, antigravityModels(), nil)

	app.reportSource("antigravity", errors.New("Google Antigravity model discovery: no route to host"))
	app.clearSourceError("codex")
	if app.lastError == "" {
		t.Fatalf("unrelated source should not clear antigravity error")
	}
	app.clearSourceError("antigravity")
	if app.lastError != "" || app.lastErrorSource != "" {
		t.Fatalf("matching source should clear error, got error=%q source=%q", app.lastError, app.lastErrorSource)
	}

	app.report(errors.New("actionable error"))
	app.clearSourceError("antigravity")
	if app.lastError != "actionable error" {
		t.Fatalf("background watcher recovery should not clear unattributed actionable error, got %q", app.lastError)
	}
}

func TestTogglesSucceedWhileAnotherRequestIsRunning(t *testing.T) {
	app, _ := antigravityTestApp(t, antigravityModels(), nil)
	app.routes.RLock()
	defer app.routes.RUnlock()

	if err := app.toggleAntigravity(); err != nil {
		t.Fatalf("toggleAntigravity while another request is running: %v", err)
	}
	if !app.snapshot().Antigravity {
		t.Fatalf("expected Antigravity to be enabled")
	}
}



