package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCodexImageBudgets(t *testing.T) {
	old := pngDataPrefix + base64.StdEncoding.EncodeToString(largePNGFixture(t, 1400, 110))
	large := pngDataPrefix + base64.StdEncoding.EncodeToString(largePNGFixture(t, 1700, 520))
	soft := compressImageDataURL(old, 1280, 80)
	hard := compressImageDataURL(old, 1024, 75)
	small := compressImageDataURL(old, 800, 65)
	current := compressImageDataURL(large, 1600, 85)
	var cache pngPayloadOptimizer
	for _, tc := range []struct {
		name                             string
		size                             int
		wantFirst, wantSecond, wantLarge string
	}{
		{"at soft limit", 20_000_000, old, old, large},
		{"stop after oldest", 20_000_001, soft, old, large},
		{"protect current at hard limit", 30_000_000, soft, soft, large},
		{"all history above hard limit", 30_000_001, hard, hard, large},
		{"smaller history suffices", 30_000_000 + 2*(len(old)-len(hard)) + 1, small, small, large},
		{"largest current tool image first", 30_000_000 + 2*(len(old)-len(small)) + 1, small, small, current},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := object{"type": "input_image", "image_url": old}
			second := object{"type": "input_image", "image_url": old}
			latest := object{"type": "input_image", "image_url": old}
			tool := object{"type": "input_image", "image_url": large}
			req := object{"input": []any{
				object{"role": "user", "content": []any{first}},
				object{"type": "custom_tool_call_output", "output": []any{second}},
				object{"role": "user", "content": []any{latest}},
				object{"type": "function_call_output", "output": []any{tool}},
			}}
			payload := codexPayload{cache: &cache}
			payload.prepare(req, tc.size)
			if first["image_url"] != tc.wantFirst || second["image_url"] != tc.wantSecond ||
				latest["image_url"] != old || tool["image_url"] != tc.wantLarge {
				t.Fatal("wrong tier, order or stopping point")
			}
		})
	}
}

func TestCodexRetryUsesLosslessSource(t *testing.T) {
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(largePNGFixture(t, 1400, 160))
	part := object{"type": "input_image", "image_url": url}
	req := object{"input": []any{
		object{"role": "user", "content": []any{part}},
		object{"role": "user", "content": "continue"},
	}}
	payload := codexPayload{cache: &pngPayloadOptimizer{}}
	if !payload.prepare(req, 20_000_001) {
		t.Fatal("expected proactive conversion")
	}
	payload.record(context.Background(), 20_000_001-len(url)+len(str(part["image_url"])))
	if !payload.retry(req) || part["image_url"] != compressImageDataURL(url, 800, 65) {
		t.Fatal("retry should use the original image, not the first JPEG")
	}
	if payload.retry(req) {
		t.Fatal("retried twice")
	}
}

func TestCodexProactiveCompressionBeforeUpload(t *testing.T) {
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(largePNGFixture(t, 1600, 900))
	input := []any{}
	for range 6 {
		input = append(input, object{"role": "user", "content": []any{object{"type": "input_image", "image_url": url}}})
	}
	body := jsonBytes(object{"model": "gpt-test", "input": input})
	calls := 0
	a := testApp(t, func(r *http.Request) (*http.Response, error) {
		calls++
		data, err := io.ReadAll(r.Body)
		if err != nil || len(data) > 30_000_000 || bytes.Count(data, []byte(pngDataPrefix)) != 1 ||
			bytes.Count(data, []byte("data:image/jpeg;base64,")) != 5 {
			t.Fatal("unexpected first upload", err, len(data))
		}
		t.Logf("six screenshots: %d -> %d bytes", len(body), len(data))
		return response(200, object{"status": "completed"}), nil
	})
	a.state = session{Token: "account", Codex: true}
	a.bearer, a.expiry = "current", float64(time.Now().Add(time.Hour).Unix())
	a.models.sessionStarted = true
	w := httptest.NewRecorder()
	a.codex(w, httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body)))
	if calls != 1 || w.Code != 200 {
		t.Fatal("expected a single successful upload", calls, w.Code)
	}
}

func TestCodexChatBudgetUsesConvertedBody(t *testing.T) {
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(largePNGFixture(t, 1200, 128))
	body := jsonBytes(object{"model": "chat-only", "input": []any{
		object{"role": "user", "content": []any{object{"type": "input_image", "image_url": url}}},
		object{"type": "reasoning", "encrypted_content": strings.Repeat("x", 20_000_000)},
		object{"role": "user", "content": "next"},
	}})
	a := testApp(t, func(r *http.Request) (*http.Response, error) {
		data, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/chat/completions" || len(data) >= 20_000_000 || !bytes.Contains(data, []byte(pngDataPrefix)) {
			t.Fatal("compressed based on discarded input instead of the outgoing body", err, len(data))
		}
		return chatCompletionSSEResponse("ok"), nil
	})
	a.state = session{Token: "account", Codex: true}
	a.bearer, a.expiry = "current", float64(time.Now().Add(time.Hour).Unix())
	a.models.sessionStarted = true
	a.models.latest["chat-only"] = modelEntry{Model: object{"supported_endpoints": []any{"/chat/completions"}}}
	w := httptest.NewRecorder()
	a.codex(w, httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body)))
	if w.Code != 200 {
		t.Fatal("adapted request failed", w.Code)
	}
}
