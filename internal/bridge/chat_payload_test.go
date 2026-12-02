package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func largePNGFixture(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	var state uint32 = 0x12345678
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			// Deterministic pseudo-random pixels so PNG stays >3 MB even after lossless zlib,
			// while JPEG compression shrinks it well below the budget.
			state = state*1664525 + 1013904223
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(state >> 24),
				G: uint8(state >> 16),
				B: uint8(state >> 8),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testAntigravityApp(t *testing.T, roundTrip func(*http.Request) (*http.Response, error)) *App {
	t.Helper()
	a := testApp(t, roundTrip)
	a.state = session{Token: "account", Antigravity: true}
	a.bearer, a.expiry = "current", float64(time.Now().Add(time.Hour).Unix())
	a.rawModels = []object{{
		"id":                  "gemini-4-neon",
		"name":                "Gemini 4 Neon",
		"supported_endpoints": []any{"/chat/completions"},
		"capabilities": object{
			"supports": object{
				"reasoning_effort": []any{"low", "medium", "high"},
				"vision":           true,
			},
			"limits": object{
				"max_context_window_tokens": 1048576,
				"max_output_tokens":         65536,
			},
		},
	}}
	a.rawAt = time.Now()
	return a
}

func chatCompletionSSEResponse(text string) *http.Response {
	chunk := `data: {"id":"chatcmpl-1","model":"gemini-4-neon","choices":[{"index":0,"delta":{"role":"assistant","content":"` + text + `"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	resp := response(http.StatusOK, nil)
	resp.Header.Set("Content-Type", "text/event-stream")
	resp.Body = io.NopCloser(strings.NewReader(chunk))
	return resp
}

func TestChatCompletionsLosslessPNGOptimization(t *testing.T) {
	logs := captureDiagnostics(t)
	original := pngFixture(t)
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(original)
	payload := jsonBytes(object{
		"model":  "gemini-4-neon",
		"stream": false,
		"messages": []any{
			object{
				"role": "user",
				"content": []any{
					object{"type": "text", "text": "describe"},
					object{"type": "image_url", "image_url": object{"url": url}},
				},
			},
		},
	})
	var upstreamBytes int
	a := testAntigravityApp(t, func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		upstreamBytes = len(data)
		got, err := readObject(bytes.NewReader(data), 4<<20)
		if err != nil {
			t.Fatal(err)
		}
		gotURL := str(nested(arr(obj(arr(got["messages"])[0])["content"])[1], "image_url", "url"))
		if !strings.HasPrefix(gotURL, pngDataPrefix) {
			t.Fatalf("expected lossless PNG to stay PNG, got prefix %q", gotURL[:min(len(gotURL), 32)])
		}
		decoded, err := base64.StdEncoding.DecodeString(gotURL[len(pngDataPrefix):])
		if err != nil {
			t.Fatal(err)
		}
		assertLosslessPNG(t, original, decoded)
		return response(http.StatusOK, object{
			"id":      "chatcmpl-1",
			"choices": []any{object{"index": 0, "message": object{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
		}), nil
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(payload))
	req.Header.Set("Authorization", "Bearer PROXY_MANAGED")
	w := httptest.NewRecorder()
	a.antigravity(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if upstreamBytes >= len(payload) {
		t.Fatalf("expected lossless PNG to shrink payload: before=%d after=%d", len(payload), upstreamBytes)
	}
	if !strings.Contains(logs.String(), "lossless_png images=1") {
		t.Fatalf("expected lossless_png diagnostic log, got: %s", logs.String())
	}
}

func TestAntigravityProactiveImageCompressionAvoids413(t *testing.T) {
	logs := captureDiagnostics(t)
	// Create a large high-res PNG (~3.5+ MB -> ~4.7+ MB base64, exceeding chatCompletionsPayloadBudget).
	pngData := largePNGFixture(t, 1200, 1000)
	if len(pngData) < 3_000_000 {
		t.Fatalf("fixture too small: %d bytes", len(pngData))
	}
	geminiBody := jsonBytes(object{
		"contents": []any{
			object{
				"role": "user",
				"parts": []any{
					object{"text": "What is in this screenshot?"},
					object{"inlineData": object{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(pngData)}},
				},
			},
		},
	})

	calls := 0
	var upstreamLen int
	a := testAntigravityApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		data, _ := io.ReadAll(r.Body)
		upstreamLen = len(data)
		if len(data) > chatCompletionsPayloadBudget {
			resp := response(http.StatusRequestEntityTooLarge, nil)
			resp.Header.Set("Content-Type", "text/plain")
			resp.Body = io.NopCloser(strings.NewReader("Request Entity Too Large\n"))
			return resp, nil
		}
		got, err := readObject(bytes.NewReader(data), 8<<20)
		if err != nil {
			t.Fatal(err)
		}
		gotURL := str(nested(arr(obj(arr(got["messages"])[0])["content"])[1], "image_url", "url"))
		if !strings.HasPrefix(gotURL, "data:image/jpeg;base64,") {
			t.Fatalf("expected JPEG data URI after proactive compression, got %q", gotURL[:min(len(gotURL), 40)])
		}
		jpgBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(gotURL, "data:image/jpeg;base64,"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := jpeg.Decode(bytes.NewReader(jpgBytes)); err != nil {
			t.Fatalf("compressed image is not valid JPEG: %v", err)
		}
		return chatCompletionSSEResponse("Looks good"), nil
	})

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon@medium:streamGenerateContent?alt=sse", bytes.NewReader(geminiBody))
	w := httptest.NewRecorder()
	a.antigravity(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 after proactive image compression, got %d: %s", w.Code, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("expected single upstream call after proactive compression, got %d", calls)
	}
	if upstreamLen > chatCompletionsPayloadBudget {
		t.Fatalf("expected upstream payload <= %d, got %d", chatCompletionsPayloadBudget, upstreamLen)
	}
	if !strings.Contains(w.Body.String(), "Looks good") {
		t.Fatalf("missing streamed response: %s", w.Body.String())
	}
	if !strings.Contains(logs.String(), "image_compress") {
		t.Fatalf("expected image_compress diagnostic log, got: %s", logs.String())
	}
}

func TestAntigravity413RecoveryOmitsOlderImagesFirst(t *testing.T) {
	logs := captureDiagnostics(t)
	// Two WebP data URIs (undecodable by stdlib -> tests fallback to omit_older_images, then success).
	fakeImg := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("W"), 40000))
	geminiBody := jsonBytes(object{
		"contents": []any{
			object{
				"role": "user",
				"parts": []any{
					object{"text": "First screenshot"},
					object{"inlineData": object{"mimeType": "image/webp", "data": fakeImg}},
				},
			},
			object{
				"role":  "model",
				"parts": []any{object{"text": "Got it"}},
			},
			object{
				"role": "user",
				"parts": []any{
					object{"text": "Latest screenshot"},
					object{"inlineData": object{"mimeType": "image/webp", "data": fakeImg}},
				},
			},
		},
	})

	calls := 0
	a := testAntigravityApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		data, _ := io.ReadAll(r.Body)
		if calls == 1 {
			resp := response(http.StatusRequestEntityTooLarge, nil)
			resp.Header.Set("Content-Type", "text/plain")
			resp.Body = io.NopCloser(strings.NewReader("Request Entity Too Large\n"))
			return resp, nil
		}
		got, err := readObject(bytes.NewReader(data), 4<<20)
		if err != nil {
			t.Fatal(err)
		}
		msgs := arr(got["messages"])
		firstParts := arr(obj(msgs[0])["content"])
		lastParts := arr(obj(msgs[2])["content"])
		if str(obj(firstParts[1])["type"]) != "text" || !strings.Contains(str(obj(firstParts[1])["text"]), "Earlier image omitted") {
			t.Fatalf("expected earlier image to be replaced with placeholder, got %v", firstParts[1])
		}
		if str(obj(lastParts[1])["type"]) != "image_url" {
			t.Fatalf("expected latest image to be preserved on omit_older_images retry, got %v", lastParts[1])
		}
		return chatCompletionSSEResponse("Recovered"), nil
	})

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon@medium:streamGenerateContent?alt=sse", bytes.NewReader(geminiBody))
	w := httptest.NewRecorder()
	a.antigravity(w, req)

	if w.Code != http.StatusOK || calls != 2 {
		t.Fatalf("expected 200 on 2nd attempt, got code=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
	if !strings.Contains(logs.String(), "strategy=omit_older_images") {
		t.Fatalf("expected omit_older_images retry log, got: %s", logs.String())
	}
}

func TestAntigravity413RecoveryTruncatesOversizedToolOutput(t *testing.T) {
	logs := captureDiagnostics(t)
	hugeOutput := "HEAD_MARKER_" + strings.Repeat("x", 1_500_000) + "_TAIL_MARKER"
	geminiBody := jsonBytes(object{
		"contents": []any{
			object{
				"role":  "user",
				"parts": []any{object{"text": "Run the build"}},
			},
			object{
				"role": "model",
				"parts": []any{object{
					"functionCall": object{"id": "call_1", "name": "run_cmd", "args": object{"cmd": "build"}},
				}},
			},
			object{
				"role": "user",
				"parts": []any{object{
					"functionResponse": object{"id": "call_1", "name": "run_cmd", "response": hugeOutput},
				}},
			},
		},
	})

	calls := 0
	a := testAntigravityApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		data, _ := io.ReadAll(r.Body)
		if calls == 1 {
			resp := response(http.StatusRequestEntityTooLarge, nil)
			resp.Header.Set("Content-Type", "text/plain")
			resp.Body = io.NopCloser(strings.NewReader("Request Entity Too Large\n"))
			return resp, nil
		}
		got, err := readObject(bytes.NewReader(data), 4<<20)
		if err != nil {
			t.Fatal(err)
		}
		toolMsg := obj(arr(got["messages"])[2])
		content := str(toolMsg["content"])
		if !strings.HasPrefix(content, "HEAD_MARKER_") || !strings.HasSuffix(content, "_TAIL_MARKER") {
			t.Fatalf("expected head and tail preserved after truncation")
		}
		if !strings.Contains(content, "truncated to fit upstream request size limit") {
			t.Fatalf("expected truncation marker in tool output")
		}
		if len(data) >= len(hugeOutput) {
			t.Fatalf("expected shrunk payload, got %d", len(data))
		}
		return chatCompletionSSEResponse("Truncated and recovered"), nil
	})

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon@medium:streamGenerateContent?alt=sse", bytes.NewReader(geminiBody))
	w := httptest.NewRecorder()
	a.antigravity(w, req)

	if w.Code != http.StatusOK || calls != 2 {
		t.Fatalf("expected 200 on 2nd attempt, got code=%d calls=%d body=%s", w.Code, calls, w.Body.String())
	}
	if !strings.Contains(logs.String(), "strategy=truncate_tool_outputs") {
		t.Fatalf("expected truncate_tool_outputs retry log, got: %s", logs.String())
	}
}

func TestAntigravity413SmallPayloadDoesNotRetry(t *testing.T) {
	geminiBody := jsonBytes(object{
		"contents": []any{
			object{"role": "user", "parts": []any{object{"text": "hi"}}},
		},
	})
	calls := 0
	a := testAntigravityApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		resp := response(http.StatusRequestEntityTooLarge, object{"error": object{"message": "too big"}})
		return resp, nil
	})

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-neon@medium:streamGenerateContent?alt=sse", bytes.NewReader(geminiBody))
	w := httptest.NewRecorder()
	a.antigravity(w, req)

	if w.Code != http.StatusRequestEntityTooLarge || calls != 1 {
		t.Fatalf("expected single 413 without retry, got code=%d calls=%d", w.Code, calls)
	}
	var got object
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	msg := str(nested(got, "error", "message"))
	if !strings.Contains(msg, "Request too large for GitHub Copilot") || strings.HasPrefix(msg, "{") {
		t.Fatalf("expected clean extracted error message, got %q", msg)
	}
}
