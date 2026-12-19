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

func freefallModels() []object {
	return []object{
		{
			"id":                  "gpt-5.4",
			"name":                "GPT-5.4",
			"vendor":              "openai",
			"supported_endpoints": []any{"/chat/completions", "/responses"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": true, "reasoning_effort": []any{"low", "medium", "high"}},
				"limits":   object{"max_context_window_tokens": 272000, "max_output_tokens": 128000},
			},
		},
		{
			"id":                  "gpt-6-luna",
			"name":                "GPT-6 Luna",
			"vendor":              "openai",
			"supported_endpoints": []any{"/responses"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": true, "reasoning_effort": []any{"low", "medium", "high"}},
				"limits":   object{"max_context_window_tokens": 400000, "max_output_tokens": 128000},
			},
		},
		{
			"id":                  "claude-sonnet-4.6",
			"name":                "Claude Sonnet 4.6",
			"vendor":              "anthropic",
			"supported_endpoints": []any{"/chat/completions"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": true},
				"limits":   object{"max_context_window_tokens": 200000, "max_output_tokens": 64000},
			},
		},
		{
			"id":                  "gemini-2.5-pro",
			"name":                "Gemini 2.5 Pro",
			"vendor":              "google",
			"supported_endpoints": []any{"/chat/completions"},
			"policy":              object{"state": "enabled"},
			"capabilities": object{
				"type":     "chat",
				"supports": object{"tool_calls": true, "streaming": true, "vision": true},
				"limits":   object{"max_context_window_tokens": 1000000, "max_output_tokens": 65536},
			},
		},
	}
}

func freefallTestApp(t *testing.T, models []object, transport roundTripFunc) *App {
	t.Helper()
	a := testApp(t, transport)
	a.state = session{Token: "freefall-test-account", Username: "tester"}
	a.bearer, a.expiry = "freefall-test-bearer", float64(time.Now().Add(time.Hour).Unix())
	a.rawModels = models
	a.rawAt = time.Now()
	return a
}

func freefallCall(a *App, method, path string, body []byte, hdrs map[string]string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.freefall(rec, req)
	return rec
}

func TestFreefallNewFileInjectIdempotentAndCleanupOnRestore(t *testing.T) {
	a := freefallTestApp(t, freefallModels(), nil)
	cfgPath := a.freefallConfigPath()

	// Enable via control API.
	res := controlCall(a, "/api/toggle-freefall", object{})
	if res.Code != 200 {
		t.Fatalf("toggle enable failed: %d %s", res.Code, res.Body.String())
	}
	var toggleBody object
	_ = json.Unmarshal(res.Body.Bytes(), &toggleBody)
	if toggleBody["freefallEnabled"] != true {
		t.Fatalf("expected freefallEnabled=true, got %#v", toggleBody)
	}

	// Verify /api/status exposes freefallEnabled and freefallURL.
	statusRes := controlCall(a, "/api/status", nil)
	var statusBody object
	_ = json.Unmarshal(statusRes.Body.Bytes(), &statusBody)
	if statusBody["freefallEnabled"] != true || statusBody["freefallURL"] != a.FreefallURL() {
		t.Fatalf("unexpected status: %#v", statusBody)
	}

	firstContent, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("expected config.toml to be created: %v", err)
	}
	for _, want := range []string{
		"[base_urls]",
		`ollama = "` + a.FreefallURL() + `"`,
		`openai-compatible = "` + a.FreefallURL() + `"`,
		`openai = "` + a.FreefallURL() + `"`,
		`anthropic = "` + a.FreefallURL() + `"`,
		`gemini = "` + a.FreefallGeminiURL() + `"`,
		`openrouter = "` + a.FreefallURL() + `"`,
		`deepseek = "` + a.FreefallURL() + `"`,
	} {
		if !strings.Contains(string(firstContent), want) {
			t.Fatalf("config.toml missing %q:\n%s", want, string(firstContent))
		}
	}

	// Idempotent double inject must not duplicate keys/tables or overwrite restore metadata.
	if err := a.injectFreefall(); err != nil {
		t.Fatalf("second injectFreefall failed: %v", err)
	}
	secondContent, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstContent, secondContent) {
		t.Fatalf("double inject modified config.toml:\nfirst:\n%s\nsecond:\n%s", firstContent, secondContent)
	}
	if strings.Count(string(secondContent), "[base_urls]") != 1 {
		t.Fatalf("duplicate [base_urls] section:\n%s", secondContent)
	}

	// Disable via control API; newly created file must be removed cleanly.
	res2 := controlCall(a, "/api/toggle-freefall", object{})
	if res2.Code != 200 {
		t.Fatalf("toggle disable failed: %d %s", res2.Code, res2.Body.String())
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected newly created config.toml to be deleted on restore, err=%v", err)
	}
	if _, err := os.Stat(a.path("freefall-restore.json")); !os.IsNotExist(err) {
		t.Fatalf("expected restore journal to be removed, err=%v", err)
	}
}

func TestFreefallSurgicalInjectAndRestorePreservesUserConfigAndEdits(t *testing.T) {
	a := freefallTestApp(t, freefallModels(), nil)
	cfgPath := a.freefallConfigPath()

	original := strings.Join([]string{
		`# Freefall user configuration`,
		`provider = "ollama"`,
		`model = "qwen3"`,
		``,
		`[ollama]`,
		`keep_alive = "5m"`,
		``,
		`[base_urls]`,
		`# User custom endpoints`,
		`whisper-local = "http://127.0.0.1:8178"`,
		`openai = "https://custom.openai.example/v1" # keep inline comment`,
		`"openai-compatible" = "http://127.0.0.1:11434/v1"`,
		``,
		`[confirmations]`,
		`dangerous = true`,
		``,
	}, "\n")
	if err := writeAtomic(cfgPath, []byte(original)); err != nil {
		t.Fatal(err)
	}

	if err := a.injectFreefall(); err != nil {
		t.Fatal(err)
	}
	// Double inject should stay idempotent and preserve the original backup values.
	if err := a.injectFreefall(); err != nil {
		t.Fatal(err)
	}

	injected, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	injectedStr := string(injected)
	for _, preserved := range []string{
		`# Freefall user configuration`,
		`provider = "ollama"`,
		`model = "qwen3"`,
		`[ollama]`,
		`keep_alive = "5m"`,
		`# User custom endpoints`,
		`whisper-local = "http://127.0.0.1:8178"`,
		`[confirmations]`,
		`dangerous = true`,
		`gemini = "` + a.FreefallGeminiURL() + `"`,
		`openai = "` + a.FreefallURL() + `"`,
		`openai-compatible = "` + a.FreefallURL() + `"`,
	} {
		if !strings.Contains(injectedStr, preserved) {
			t.Fatalf("injected config missing %q:\n%s", preserved, injectedStr)
		}
	}

	// Simulate user manually editing deepseek to a custom URL while Kobashi is enabled.
	edited := strings.Replace(injectedStr, `deepseek = "`+a.FreefallURL()+`"`, `deepseek = "https://user-override.deepseek.example/v1"`, 1)
	if err := writeAtomic(cfgPath, []byte(edited)); err != nil {
		t.Fatal(err)
	}

	if err := a.restoreFreefall(); err != nil {
		t.Fatal(err)
	}

	restoredBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	restored := string(restoredBytes)
	if err := validateCodexTOML(restoredBytes); err != nil {
		t.Fatalf("restored TOML invalid: %v\n%s", err, restored)
	}
	for _, want := range []string{
		`# Freefall user configuration`,
		`provider = "ollama"`,
		`[ollama]`,
		`keep_alive = "5m"`,
		`whisper-local = "http://127.0.0.1:8178"`,
		`openai = "https://custom.openai.example/v1" # keep inline comment`,
		`"openai-compatible" = "http://127.0.0.1:11434/v1"`,
		`deepseek = "https://user-override.deepseek.example/v1"`,
		`[confirmations]`,
		`dangerous = true`,
	} {
		if !strings.Contains(restored, want) {
			t.Fatalf("restored config missing %q:\n%s", want, restored)
		}
	}
	for _, unwanted := range []string{
		a.FreefallURL(),
		a.FreefallGeminiURL(),
		"ollama =",
		"anthropic =",
		"gemini =",
		"openrouter =",
	} {
		if strings.Contains(restored, unwanted) {
			t.Fatalf("restored config retained injected %q:\n%s", unwanted, restored)
		}
	}
}

func TestFreefallExistingConfigWithoutBaseURLsRemovesEmptyTableOnRestore(t *testing.T) {
	a := freefallTestApp(t, freefallModels(), nil)
	cfgPath := a.freefallConfigPath()

	original := "provider = \"openai\"\n\n[confirmations]\ndangerous = true\n"
	if err := writeAtomic(cfgPath, []byte(original)); err != nil {
		t.Fatal(err)
	}
	if err := a.injectFreefall(); err != nil {
		t.Fatal(err)
	}
	if err := a.restoreFreefall(); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(restored), "[base_urls]") {
		t.Fatalf("expected Kobashi-created empty [base_urls] table to be removed:\n%s", restored)
	}
	if string(restored) != original {
		t.Fatalf("expected exact original config restored:\nwant:\n%q\ngot:\n%q", original, string(restored))
	}
}

func TestFreefallProxyKeylessRoutesOriginAndPausedState(t *testing.T) {
	a := freefallTestApp(t, freefallModels(), nil)

	// Healthz works even when paused.
	rec := freefallCall(a, "GET", "/healthz", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("expected 200 on /healthz, got %d", rec.Code)
	}

	// Browser Origin must be rejected with 403.
	rec = freefallCall(a, "GET", "/v1/models", nil, map[string]string{"Origin": "https://evil.example"})
	if rec.Code != 403 {
		t.Fatalf("expected 403 on Origin header, got %d", rec.Code)
	}

	// Paused Freefall rejects inference endpoints across all protocols.
	for _, tc := range []struct{ method, path string }{
		{"GET", "/v1/models"},
		{"GET", "/api/tags"},
		{"POST", "/v1/chat/completions"},
		{"POST", "/v1/responses"},
		{"POST", "/v1/messages"},
		{"GET", "/v1beta/models"},
		{"POST", "/v1beta/models/gemini-2.5-pro:generateContent"},
	} {
		rec = freefallCall(a, tc.method, tc.path, []byte(`{}`), nil)
		if rec.Code != 401 {
			t.Fatalf("paused %s %s expected 401, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Enable Freefall.
	a.state.Freefall = true

	// Keyless GET /v1/models and /models.
	for _, p := range []string{"/v1/models", "/models"} {
		rec = freefallCall(a, "GET", p, nil, nil)
		if rec.Code != 200 {
			t.Fatalf("GET %s expected 200, got %d: %s", p, rec.Code, rec.Body.String())
		}
		var list object
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if list["object"] != "list" || len(arr(list["data"])) != 4 {
			t.Fatalf("unexpected model list for %s: %s", p, rec.Body.String())
		}
	}

	// Keyless GET /api/tags (Ollama-compatible).
	rec = freefallCall(a, "GET", "/api/tags", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("GET /api/tags expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var tags object
	if err := json.Unmarshal(rec.Body.Bytes(), &tags); err != nil || len(arr(tags["models"])) != 4 {
		t.Fatalf("unexpected /api/tags payload: %s", rec.Body.String())
	}

	// Disconnected account rejects requests even if Freefall flag is true.
	a.state.Token = ""
	rec = freefallCall(a, "GET", "/v1/models", nil, nil)
	if rec.Code != 401 {
		t.Fatalf("disconnected account expected 401, got %d", rec.Code)
	}
}

func TestFreefallChatCompletionsSanitizationAndResponsesFallbackWithTemperatureRetry(t *testing.T) {
	var seenBodies []object
	var seenPaths []string
	a := freefallTestApp(t, freefallModels(), func(r *http.Request) (*http.Response, error) {
		seenPaths = append(seenPaths, r.URL.Path)
		var body object
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		seenBodies = append(seenBodies, body)

		if r.URL.Path == "/v1/responses" {
			// Simulate Responses-only model rejecting temperature on first try (Bug B).
			if _, hasTemp := body["temperature"]; hasTemp {
				return response(400, object{
					"error": object{
						"code":    "invalid_request_body",
						"message": "Unsupported parameter: 'temperature' is not supported with this model.",
					},
				}), nil
			}
			return response(200, object{
				"id":         "resp_luna_1",
				"status":     "completed",
				"created_at": 1700000000,
				"output": []any{
					object{
						"type":    "message",
						"content": []any{object{"type": "output_text", "text": "luna saw the frame"}},
					},
				},
			}), nil
		}

		return response(200, object{
			"id":      "chatcmpl_1",
			"object":  "chat.completion",
			"model":   body["model"],
			"choices": []any{object{"index": 0, "message": object{"role": "assistant", "content": "chat ok"}, "finish_reason": "stop"}},
		}), nil
	})
	a.state.Freefall = true

	// 1. Chat-native model with Freefall's ollama/openrouter fields & JPEG image_url, NO API key.
	chatPayload := object{
		"model":            "gpt-5.4",
		"think":            false,
		"reasoning_effort": "none",
		"reasoning":        object{"enabled": false},
		"usage":            object{"include": true},
		"temperature":      0.2,
		"messages": []any{
			object{
				"role": "user",
				"content": []any{
					object{"type": "text", "text": "describe screen"},
					object{"type": "image_url", "image_url": object{"url": "data:image/jpeg;base64,/9j/4AAQ"}},
				},
			},
		},
	}
	rec := freefallCall(a, "POST", "/v1/chat/completions", jsonBytes(chatPayload), nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "chat ok") {
		t.Fatalf("chat-native failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(seenBodies) != 1 || seenPaths[0] != "/chat/completions" {
		t.Fatalf("unexpected upstream calls: paths=%v", seenPaths)
	}
	sent := seenBodies[0]
	for _, forbidden := range []string{"think", "reasoning_effort", "reasoning", "usage"} {
		if _, exists := sent[forbidden]; exists {
			t.Fatalf("sanitization failed to strip %q: %#v", forbidden, sent)
		}
	}

	// 2. Responses-only model (`gpt-6-luna`) with think:false, reasoning_effort:"none", temperature:0.2, JPEG image_url.
	seenBodies = nil
	seenPaths = nil
	lunaPayload := clone(chatPayload)
	lunaPayload["model"] = "gpt-6-luna"
	rec = freefallCall(a, "POST", "/v1/chat/completions", jsonBytes(lunaPayload), nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "luna saw the frame") {
		t.Fatalf("Responses-only fallback with temperature retry failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(seenBodies) != 2 || seenPaths[0] != "/v1/responses" || seenPaths[1] != "/v1/responses" {
		t.Fatalf("expected 2 /v1/responses attempts (400 temperature retry -> 200), got %v", seenPaths)
	}
	if _, hasTemp := seenBodies[1]["temperature"]; hasTemp {
		t.Fatalf("temperature was not stripped on retry: %#v", seenBodies[1])
	}
	// Verify input_image was preserved through Responses translation.
	rawRetry := string(jsonBytes(seenBodies[1]))
	if !strings.Contains(rawRetry, `"type":"input_image"`) || !strings.Contains(rawRetry, "data:image/jpeg;base64,/9j/4AAQ") {
		t.Fatalf("vision image was lost in chat->responses translation: %s", rawRetry)
	}

	// 3. Unknown model must return 400 and never silently substitute.
	badPayload := object{"model": "nonexistent-model", "messages": []any{object{"role": "user", "content": "hi"}}}
	rec = freefallCall(a, "POST", "/v1/chat/completions", jsonBytes(badPayload), nil)
	if rec.Code != 400 {
		t.Fatalf("expected 400 for unavailable model, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestFreefallResponsesMessagesAndGeminiSnakeCaseVision(t *testing.T) {
	var lastPath string
	var lastBody object
	a := freefallTestApp(t, freefallModels(), func(r *http.Request) (*http.Response, error) {
		lastPath = r.URL.Path
		lastBody = nil
		_ = json.NewDecoder(r.Body).Decode(&lastBody)

		if r.URL.Path == "/v1/responses" {
			stream := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ff\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"responses ok\"}]}]}}\n\n"
			res := response(200, nil)
			res.Header.Set("Content-Type", "text/event-stream")
			res.Body = io.NopCloser(strings.NewReader(stream))
			return res, nil
		}

		// /chat/completions streaming response (used by Anthropic /v1/messages & Gemini streamGenerateContent)
		stream := "data: {\"id\":\"chat_1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"vision ok\"}}]}\n\n" +
			"data: {\"id\":\"chat_1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n" +
			"data: [DONE]\n\n"
		res := response(200, nil)
		res.Header.Set("Content-Type", "text/event-stream")
		res.Body = io.NopCloser(strings.NewReader(stream))
		return res, nil
	})
	a.state.Freefall = true

	// 1. POST /v1/responses with input_image (OpenAI Responses provider, keyless).
	respReq := object{
		"model":             "gpt-6-luna",
		"stream":            true,
		"store":             false,
		"max_output_tokens": 512,
		"input": []any{
			object{
				"role": "user",
				"content": []any{
					object{"type": "input_text", "text": "check screen"},
					object{"type": "input_image", "image_url": "data:image/jpeg;base64,AAAA"},
				},
			},
		},
	}
	rec := freefallCall(a, "POST", "/v1/responses", jsonBytes(respReq), nil)
	if rec.Code != 200 || lastPath != "/v1/responses" || !strings.Contains(rec.Body.String(), "responses ok") {
		t.Fatalf("/v1/responses failed: code=%d path=%s body=%s", rec.Code, lastPath, rec.Body.String())
	}

	// 2. POST /v1/responses targeting a chat-only model (`claude-sonnet-4.6`) translates via responsesViaChat.
	chatOnlyRespReq := clone(respReq)
	chatOnlyRespReq["model"] = "claude-sonnet-4.6"
	rec = freefallCall(a, "POST", "/v1/responses", jsonBytes(chatOnlyRespReq), nil)
	if rec.Code != 200 || lastPath != "/chat/completions" || !strings.Contains(rec.Body.String(), "vision ok") {
		t.Fatalf("/v1/responses chat-only fallback failed: code=%d path=%s body=%s", rec.Code, lastPath, rec.Body.String())
	}

	// 3. POST /v1/messages (Anthropic SSE + base64 image, keyless).
	msgReq := object{
		"model":      "claude-sonnet-4.6",
		"max_tokens": 256,
		"stream":     true,
		"messages": []any{
			object{
				"role": "user",
				"content": []any{
					object{"type": "text", "text": "look"},
					object{"type": "image", "source": object{"type": "base64", "media_type": "image/jpeg", "data": "BBBB"}},
				},
			},
		},
	}
	rec = freefallCall(a, "POST", "/v1/messages", jsonBytes(msgReq), nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "event: message_start") ||
		!strings.Contains(rec.Body.String(), `"text":"vision ok"`) ||
		!strings.Contains(rec.Body.String(), "event: message_stop") {
		t.Fatalf("/v1/messages SSE failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(string(jsonBytes(lastBody)), "data:image/jpeg;base64,BBBB") {
		t.Fatalf("Anthropic base64 image lost: %#v", lastBody)
	}

	// 4. POST /v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse with snake_case inline_data (Bug A).
	gemReq := `{
		"contents": [{
			"role": "user",
			"parts": [
				{"text": "what is on screen?"},
				{"inline_data": {"mime_type": "image/jpeg", "data": "CCCC"}}
			]
		}],
		"generationConfig": {"temperature": 0.2, "maxOutputTokens": 256}
	}`
	rec = freefallCall(a, "POST", "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse", []byte(gemReq), nil)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(rec.Body.String(), `"text":"vision ok"`) {
		t.Fatalf("Gemini SSE with snake_case inline_data failed: code=%d ct=%s body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	sentGemini := string(jsonBytes(lastBody))
	if !strings.Contains(sentGemini, `"type":"image_url"`) || !strings.Contains(sentGemini, "data:image/jpeg;base64,CCCC") {
		t.Fatalf("snake_case inline_data was dropped instead of converting to image_url: %s", sentGemini)
	}
}

func TestGeminiPartSnakeCaseInlineDataAndFileData(t *testing.T) {
	raw := `{
		"contents": [{
			"role": "user",
			"parts": [
				{"text": "inspect"},
				{"inline_data": {"mime_type": "image/png", "data": "iVBORw0KGgo="}},
				{"file_data": {"mime_type": "image/webp", "file_uri": "https://example.com/frame.webp"}}
			]
		}]
	}`
	var req geminiRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	oai := geminiRequestToOpenAI(&req, "gemini-2.5-pro", false)
	encoded := string(jsonBytes(oai))
	if !strings.Contains(encoded, "data:image/png;base64,iVBORw0KGgo=") {
		t.Fatalf("snake_case inline_data missing in OpenAI payload: %s", encoded)
	}
	if !strings.Contains(encoded, "https://example.com/frame.webp") {
		t.Fatalf("snake_case file_data missing in OpenAI payload: %s", encoded)
	}
}

func TestCompatRepairStripsUnsupportedTemperatureAndTopP(t *testing.T) {
	for _, field := range []string{"temperature", "top_p"} {
		body := object{
			"model":       "gpt-6-luna",
			"input":       []any{object{"role": "user", "content": "hi"}},
			"temperature": json.Number("0.2"),
			"top_p":       json.Number("0.9"),
		}
		errBody := object{
			"error": object{
				"code":    "invalid_request_body",
				"message": "Unsupported parameter: '" + field + "' is not supported with this model.",
			},
		}
		next, rules, changed := repairRequest(body, errBody)
		if !changed {
			t.Fatalf("expected repairRequest to strip %s", field)
		}
		if _, exists := next[field]; exists {
			t.Fatalf("expected %s removed from next body: %#v", field, next)
		}
		if val, ok := rules[field]; !ok || val != nil {
			t.Fatalf("expected nil constraint rule for %s, got %#v", field, rules)
		}
		if _, exists := body[field]; !exists {
			t.Fatalf("original request body was mutated")
		}
	}
}
