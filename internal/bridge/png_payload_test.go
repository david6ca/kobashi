package bridge

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func pngFixture(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 512, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 512; x++ {
			img.SetNRGBA(x, y, color.NRGBA{uint8(x), uint8(y), 71, uint8(x + y)})
		}
	}
	var data bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func pngTestChunk(kind string, payload []byte) []byte {
	chunk := make([]byte, len(payload)+12)
	binary.BigEndian.PutUint32(chunk[:4], uint32(len(payload)))
	copy(chunk[4:8], kind)
	copy(chunk[8:], payload)
	binary.BigEndian.PutUint32(chunk[len(chunk)-4:], crc32.ChecksumIEEE(chunk[4:len(chunk)-4]))
	return chunk
}

func pngStreams(t *testing.T, data []byte) (metadata, scanlines []byte) {
	t.Helper()
	var idat bytes.Buffer
	for pos := 8; pos < len(data); {
		n := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		next := pos + n + 12
		if string(data[pos+4:pos+8]) == "IDAT" {
			idat.Write(data[pos+8 : pos+8+n])
		} else {
			metadata = append(metadata, data[pos:next]...)
		}
		pos = next
	}
	r, err := zlib.NewReader(&idat)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	scanlines, err = io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func assertLosslessPNG(t *testing.T, original, compressed []byte) {
	t.Helper()
	beforeMetadata, beforeScanlines := pngStreams(t, original)
	afterMetadata, afterScanlines := pngStreams(t, compressed)
	if !bytes.Equal(beforeMetadata, afterMetadata) || !bytes.Equal(beforeScanlines, afterScanlines) {
		t.Fatal("PNG metadata or inflated image data changed")
	}
	before, err := png.Decode(bytes.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	after, err := png.Decode(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	if before.Bounds() != after.Bounds() {
		t.Fatal("image dimensions changed")
	}
	for y := before.Bounds().Min.Y; y < before.Bounds().Max.Y; y++ {
		for x := before.Bounds().Min.X; x < before.Bounds().Max.X; x++ {
			br, bg, bb, ba := before.At(x, y).RGBA()
			ar, ag, ab, aa := after.At(x, y).RGBA()
			if br != ar || bg != ag || bb != ab || ba != aa {
				t.Fatal("pixel color or alpha changed", x, y)
			}
		}
	}
}

func TestPNGRecompressionPreservesPixelsAndMetadata(t *testing.T) {
	original := pngFixture(t)
	// Preserve color information as well as arbitrary textual metadata. Test
	// chunks before and after IDAT, and multiple consecutive IDAT chunks.
	_, raw := pngStreams(t, original)
	var encoded bytes.Buffer
	w, err := zlib.NewWriterLevel(&encoded, zlib.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(raw)
	_ = w.Close()
	data := append([]byte{}, original[:33]...)
	data = append(data, pngTestChunk("gAMA", []byte{0, 0, 177, 143})...)
	data = append(data, pngTestChunk("sRGB", []byte{0})...)
	data = append(data, pngTestChunk("tEXt", []byte("Description\x00reference image"))...)
	mid := encoded.Len() / 2
	data = append(data, pngTestChunk("IDAT", encoded.Bytes()[:mid])...)
	data = append(data, pngTestChunk("IDAT", encoded.Bytes()[mid:])...)
	data = append(data, pngTestChunk("tEXt", []byte("Author\x00preserve me"))...)
	data = append(data, pngTestChunk("IEND", nil)...)
	compressed, err := recompressPNG(data)
	if err != nil || len(compressed) >= len(data) {
		t.Fatal("fixture did not compress", err, len(data), len(compressed))
	}
	assertLosslessPNG(t, data, compressed)
	unchanged := pngFixture(t)
	unchanged[40] ^= 1 // Invalid CRC must not be silently repaired.
	var optimizer pngPayloadOptimizer
	for _, url := range []string{
		pngDataPrefix + base64.StdEncoding.EncodeToString(unchanged),
		pngDataPrefix + strings.Repeat("!", 70<<10),
		"data:image/jpeg;base64," + strings.Repeat("A", 70<<10),
		"https://example.invalid/reference.png",
	} {
		if optimizer.imageURL(url) != url {
			t.Fatal("unsupported or invalid image was changed")
		}
	}
}

func TestPNGProxyOptimizationPreservesRequestSemantics(t *testing.T) {
	for _, client := range []string{"Codex"} {
		t.Run(client, func(t *testing.T) {
			logs := captureDiagnostics(t)
			original := pngFixture(t)
			url := pngDataPrefix + base64.StdEncoding.EncodeToString(original)
			content := []any{object{"type": "input_image", "image_url": url, "detail": "original"}, object{"type": "input_text", "text": "private prompt"}}
			request := object{"model": "gpt-test", "stream": false, "max_output_tokens": json.Number("9007199254740993"),
				"input": []any{
					object{"role": "user", "content": content},
					object{"type": "custom_tool_call_output", "call_id": "call-1", "output": content},
					object{"type": "function_call_output", "call_id": "call-2", "output": content},
					object{"type": "function_call", "name": "image_gen", "arguments": string(jsonBytes(object{"reference": url}))},
				},
				"metadata": object{"reference": url},
				"tools":    []any{object{"type": "function", "name": "image_gen", "parameters": object{"type": "input_image", "image_url": url}}}}
			payload := jsonBytes(request)
			calls := 0
			a := testApp(t, func(r *http.Request) (*http.Response, error) {
				calls++
				data, _ := io.ReadAll(r.Body)
				if len(data) >= len(payload) {
					t.Fatal("payload was not reduced")
				}
				got, err := readObject(bytes.NewReader(data), 2<<20)
				if err != nil {
					t.Fatal(err)
				}
				for i, key := range []string{"content", "output", "output"} {
					part := obj(arr(obj(arr(got["input"])[i])[key])[0])
					compressed, err := base64.StdEncoding.DecodeString(str(part["image_url"])[len(pngDataPrefix):])
					if err != nil {
						t.Fatal(err)
					}
					assertLosslessPNG(t, original, compressed)
					// Restore only the image URL before comparing all other fields.
					part["image_url"] = url
				}
				if !bytes.Equal(jsonBytes(got), payload) {
					t.Fatal("text, tools, metadata, numeric values or image references changed")
				}
				return response(200, object{"status": "completed"}), nil
			})
			a.state = session{Token: "account", Codex: true, Antigravity: true}
			a.bearer, a.expiry = "current", float64(time.Now().Add(time.Hour).Unix())
			a.models.sessionStarted = true
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(payload))
			if client == "Codex" {
				a.codex(w, r)
			} else {
				r.Header.Set("Authorization", "Bearer PROXY_MANAGED")
				a.antigravity(w, r)
			}
			if calls != 1 || w.Code != 200 || !strings.Contains(logs.String(), "lossless_png images=3") {
				t.Fatal("unexpected forwarding or missing compression diagnostics", calls, w.Code)
			}
			if strings.Contains(logs.String(), "private prompt") || strings.Contains(logs.String(), "base64,") {
				t.Fatal("image or prompt leaked into logs")
			}
		})
	}
}

func TestPNGOptimizerConcurrentCache(t *testing.T) {
	original := pngFixture(t)
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(original)
	var optimizer pngPayloadOptimizer
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			next := optimizer.imageURL(url)
			compressed, err := base64.StdEncoding.DecodeString(next[len(pngDataPrefix):])
			if err != nil || len(compressed) >= len(original) {
				t.Error("concurrent optimization failed", err)
			}
		})
	}
	workers.Wait()
	if len(optimizer.entries) != 1 {
		t.Fatal("duplicate cache entries for the same image")
	}
	for i := range 40 {
		optimizer.remember(imageCacheKey{hash: [32]byte{byte(i + 1)}}, "")
	}
	if len(optimizer.entries) > 32 {
		t.Fatal("unchanged image cache grew without a bound")
	}
}

func TestCodexImageRecoveryAfter413(t *testing.T) {
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(largePNGFixture(t, 1200, 128))
	jpg := compressImageDataURL(url, 1200, 95)
	if !strings.HasPrefix(jpg, "data:image/jpeg;base64,") {
		t.Fatal("invalid JPEG fixture")
	}
	for _, path := range []string{"/v1/responses", "/v1/responses/compact"} {
		t.Run(path, func(t *testing.T) {
			logs := captureDiagnostics(t)
			imagePart := object{"type": "input_image", "image_url": url, "detail": "original"}
			jpegPart := object{"type": "input_image", "image_url": jpg}
			payload := jsonBytes(object{
				"model": "gpt-test",
				"input": []any{
					object{"role": "user", "content": []any{
						imagePart,
						object{"type": "input_text", "text": "private prompt"},
						object{"type": "input_image", "image_url": "https://example.invalid/image.png"},
						object{"type": "input_image", "file_id": "file-1"},
					}},
					object{"type": "function_call", "arguments": url},
					object{"type": "function_call_output", "call_id": "c1", "output": []any{jpegPart}},
					object{"type": "custom_tool_call_output", "call_id": "c2", "output": []any{imagePart}},
					object{"type": "message", "role": "user", "content": []any{imagePart, jpegPart}},
					object{"type": "function_call_output", "call_id": "c3", "output": []any{imagePart}},
				},
			})
			calls, firstSize := 0, 0
			var original object
			a := testApp(t, func(r *http.Request) (*http.Response, error) {
				calls++
				data, err := io.ReadAll(r.Body)
				if err != nil || r.URL.Path != path || calls > 2 {
					t.Fatal("unexpected forwarding", err, r.URL.Path, calls)
				}
				got, err := readObject(bytes.NewReader(data), 16<<20)
				if err != nil {
					t.Fatal(err)
				}
				if calls == 1 {
					original, firstSize = got, len(data)
					if !bytes.Contains(data, []byte(jpg)) || bytes.Count(data, []byte(pngDataPrefix)) != bytes.Count(payload, []byte(pngDataPrefix)) {
						t.Fatal("lossy conversion before rejection")
					}
					return response(413, object{"error": "failed to parse request"}), nil
				}
				for index, key := range map[int]string{0: "content", 2: "output", 3: "output"} {
					part := obj(responseContentParts(obj(arr(got["input"])[index]))[0])
					raw := str(part["image_url"])
					b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, "data:image/jpeg;base64,"))
					if err != nil {
						t.Fatal(err)
					}
					cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
					if err != nil || format != "jpeg" || cfg.Width != 800 {
						t.Fatal("unexpected retry image", index, err, format, cfg.Width)
					}
					part["image_url"] = obj(arr(obj(arr(original["input"])[index])[key])[0])["image_url"]
				}
				if !bytes.Equal(jsonBytes(got), jsonBytes(original)) {
					t.Fatal("current turn or non-image data changed")
				}
				if len(data) >= firstSize {
					t.Fatal("retry did not reduce request size")
				}
				if path == "/v1/responses" {
					return response(200, object{"status": "completed"}), nil
				}
				return response(413, object{"error": "failed to parse request"}), nil
			})
			a.state = session{Token: "account", Codex: true}
			a.bearer, a.expiry = "current", float64(time.Now().Add(time.Hour).Unix())
			a.models.sessionStarted = true
			w := httptest.NewRecorder()
			a.codex(w, httptest.NewRequest("POST", path, bytes.NewReader(payload)))
			if calls != 2 || !strings.Contains(logs.String(), "strategy=compress_images images=3") || strings.Contains(logs.String(), "base64,") || strings.Contains(logs.String(), "private prompt") {
				t.Fatal("unexpected retry count or diagnostics", calls)
			}
			if path == "/v1/responses" {
				if w.Code != 200 || w.Header().Get("X-Kobashi-Upstream-Status") != "" {
					t.Fatal("retry failed or leaked initial rejection", w.Code)
				}
			} else if w.Code != 400 || w.Header().Get("X-Kobashi-Upstream-Status") != "413" || !strings.Contains(w.Body.String(), "failed to parse request") {
				t.Fatal("lost final size rejection", w.Code)
			}
		})
	}
}

func TestCodexSoftBudgetRequiresEarlierTurn(t *testing.T) {
	url := pngDataPrefix + base64.StdEncoding.EncodeToString(pngFixture(t))
	imagePart := object{"type": "input_image", "image_url": url}
	tool := object{"type": "function_call_output", "output": []any{imagePart}}
	user := object{"role": "user", "content": []any{imagePart}}
	for _, input := range [][]any{{tool}, {user, tool}} {
		payload := codexPayload{cache: &pngPayloadOptimizer{}}
		if payload.prepare(object{"input": input}, 30_000_000) || imagePart["image_url"] != url {
			t.Fatal("modified an image with no later user turn")
		}
	}
}

// Optional offline verification against a recorded session; never sends images
// to an API and reports only aggregate sizes, not session content.
func TestPNGRecordedPreviewCompression(t *testing.T) {
	path := os.Getenv("KOBASHI_TEST_PNG_SESSION")
	if path == "" {
		t.Skip("KOBASHI_TEST_PNG_SESSION is not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	decoder := json.NewDecoder(f)
	var optimizer pngPayloadOptimizer
	before, after, count := 0, 0, 0
	started := time.Now()
	for {
		var record object
		if err := decoder.Decode(&record); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		for _, value := range arr(obj(record["payload"])["output"]) {
			part := obj(value)
			url := str(part["image_url"])
			if part["type"] != "input_image" || !strings.HasPrefix(url, "data:image/") {
				continue
			}
			next := optimizer.imageURL(url)
			before += len(url)
			after += len(next)
			count++
			if next != url {
				original, _ := base64.StdEncoding.DecodeString(url[len(pngDataPrefix):])
				compressed, _ := base64.StdEncoding.DecodeString(next[len(pngDataPrefix):])
				assertLosslessPNG(t, original, compressed)
			}
		}
	}
	if count == 0 || after >= before {
		t.Fatal("recorded images did not compress", count, before, after)
	}
	t.Logf("images=%d original_encoded_bytes=%d compressed_encoded_bytes=%d saved_bytes=%d duration_ms=%d", count, before, after, before-after, time.Since(started).Milliseconds())
}
