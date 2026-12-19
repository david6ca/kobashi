package bridge

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
)

type geminiImageConfig struct {
	AspectRatio string `json:"aspectRatio,omitempty"`
	ImageSize   string `json:"imageSize,omitempty"`
}

func isAntigravityImageGenerationRequest(requestedModel string, gReq *geminiRequest) bool {
	if gReq != nil && gReq.GenerationConfig != nil {
		for _, m := range gReq.GenerationConfig.ResponseModalities {
			if strings.EqualFold(strings.TrimSpace(m), "IMAGE") {
				return true
			}
		}
		if gReq.GenerationConfig.ImageConfig != nil {
			return true
		}
	}
	lower := strings.ToLower(strings.TrimSpace(requestedModel))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "flash-image") ||
		strings.Contains(lower, "pro-image") ||
		strings.Contains(lower, "imagen") ||
		strings.Contains(lower, "gpt-image") ||
		strings.Contains(lower, "nano-banana")
}

func (a *App) selectAntigravityImageModel(ctx context.Context) (object, error) {
	raw, err := a.discover(ctx, false)
	if err != nil {
		return nil, err
	}
	var best object
	for _, m := range raw {
		id := strings.TrimSpace(str(m["id"]))
		if id == "" || internalModelPattern.MatchString(id+" "+str(m["name"])+" "+str(m["description"])) {
			continue
		}
		if policy := strings.ToLower(str(nested(m, "policy", "state"))); policy != "" && policy != "enabled" {
			continue
		}
		kind := strings.ToLower(str(nested(m, "capabilities", "type")))
		eps := stringsOf(m["supported_endpoints"])
		if kind != "image" && !contains(eps, "/v1/images/generations") && !contains(eps, "/images/generations") {
			continue
		}
		if best == nil || modelLess(id, str(best["id"])) {
			best = m
		}
	}
	return best, nil
}

func antigravityAspectRatioToSize(aspectRatio string) string {
	switch strings.TrimSpace(aspectRatio) {
	case "1:1":
		return "1024x1024"
	case "16:9":
		return "1536x864"
	case "9:16":
		return "864x1536"
	case "3:2":
		return "1536x1024"
	case "2:3":
		return "1024x1536"
	case "4:3":
		return "1344x1008"
	case "3:4":
		return "1008x1344"
	case "5:4":
		return "1280x1024"
	case "4:5":
		return "1024x1280"
	case "21:9":
		return "1568x672"
	case "4:1":
		return "1536x384"
	case "1:4":
		return "384x1536"
	case "8:1":
		return "1536x192"
	case "1:8":
		return "192x1536"
	default:
		return "1024x1024"
	}
}

func extractGeminiImagePromptAndMedia(req *geminiRequest) (string, []*geminiBlob) {
	var prompts []string
	if sys := req.effectiveSystem(); sys != nil {
		for _, p := range sys.Parts {
			if t := strings.TrimSpace(p.Text); t != "" {
				prompts = append(prompts, t)
			}
		}
	}
	var images []*geminiBlob
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			if p.Thought {
				continue
			}
			if t := strings.TrimSpace(p.Text); t != "" {
				prompts = append(prompts, t)
			}
			if blob := p.effectiveInlineData(); blob != nil && strings.HasPrefix(strings.ToLower(blob.effectiveMimeType()), "image/") && strings.TrimSpace(blob.Data) != "" {
				images = append(images, blob)
			}
			if p.FunctionResponse != nil {
				for _, rp := range p.FunctionResponse.Parts {
					if blob := rp.effectiveInlineData(); blob != nil && strings.HasPrefix(strings.ToLower(blob.effectiveMimeType()), "image/") && strings.TrimSpace(blob.Data) != "" {
						images = append(images, blob)
					}
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(prompts, "\n\n")), images
}

func imageExtensionForMime(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	default:
		return "png"
	}
}

func mimeForOutputFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "jpeg", "jpg":
		return "image/jpeg"
	case "webp":
		return "image/webp"
	case "gif":
		return "image/gif"
	case "svg":
		return "image/svg+xml"
	default:
		return "image/png"
	}
}

func (a *App) copilotMultipart(ctx context.Context, path string, contentType string, body []byte) (*http.Response, error) {
	retried := false
	for {
		token, err := a.ensureToken(ctx)
		if err != nil {
			return nil, err
		}
		h := headers(token)
		h.Set("Content-Type", contentType)
		h.Set("X-Initiator", "user")
		response, err := a.request(ctx, http.MethodPost, "https://api.githubcopilot.com"+path, body, h)
		if err != nil {
			return nil, err
		}
		if response.StatusCode != 401 && response.StatusCode != 400 && response.StatusCode != 403 {
			return response, nil
		}
		data, err := readResponse(response, 16<<20)
		if err != nil {
			return nil, err
		}
		if authFailure(response.StatusCode, data) {
			a.invalidateToken(token)
			if !retried {
				retried = true
				continue
			}
		}
		response.Body = io.NopCloser(bytes.NewReader(data))
		return response, nil
	}
}

func (a *App) tryAntigravityCloudCodeImageGeneration(w http.ResponseWriter, r *http.Request, reqBody []byte, isStream bool) bool {
	state := a.snapshot()
	if !state.active() || !state.Antigravity {
		return false
	}
	var env cloudCodeGenerateEnvelope
	if err := json.Unmarshal(reqBody, &env); err != nil || len(env.Request.Contents) == 0 {
		return false
	}
	if !isAntigravityImageGenerationRequest(env.Model, &env.Request) {
		return false
	}
	imgModel, err := a.selectAntigravityImageModel(r.Context())
	if err != nil || imgModel == nil {
		return false
	}
	wantSSE := strings.EqualFold(r.URL.Query().Get("alt"), "sse") ||
		(isStream && strings.Contains(r.Header.Get("Accept"), "text/event-stream"))
	a.serveAntigravityImageGeneration(w, r, &env.Request, imgModel, env.Model, isStream, wantSSE, true)
	return true
}

func (a *App) serveAntigravityImageGeneration(
	w http.ResponseWriter,
	r *http.Request,
	gReq *geminiRequest,
	imgModel object,
	requestedModel string,
	isStream, wantSSE, wrapCloudCode bool,
) {
	modelID := str(imgModel["id"])
	prompt, inputImages := extractGeminiImagePromptAndMedia(gReq)
	if prompt == "" {
		writeGeminiError(w, http.StatusBadRequest, "image generation prompt is empty")
		return
	}
	aspectRatio := ""
	if gReq.GenerationConfig != nil && gReq.GenerationConfig.ImageConfig != nil {
		aspectRatio = gReq.GenerationConfig.ImageConfig.AspectRatio
	}
	size := antigravityAspectRatioToSize(aspectRatio)
	eps := stringsOf(imgModel["supported_endpoints"])
	useEdits := len(inputImages) > 0 && (contains(eps, "/v1/images/edits") || contains(eps, "/images/edits"))

	log.Printf("request=%s client=Antigravity image_generation requested=%q copilot_model=%q edits=%t input_images=%d size=%s",
		requestLogID(r.Context()), requestedModel, modelID, useEdits, len(inputImages), size)

	var resp *http.Response
	var err error
	if useEdits {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("model", modelID)
		_ = mw.WriteField("prompt", prompt)
		_ = mw.WriteField("size", size)
		_ = mw.WriteField("output_format", "png")
		for idx, blob := range inputImages {
			raw, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(blob.Data))
			if decErr != nil {
				raw, decErr = base64.RawStdEncoding.DecodeString(strings.TrimSpace(blob.Data))
			}
			if decErr != nil || len(raw) == 0 {
				continue
			}
			mime := blob.effectiveMimeType()
			if mime == "" {
				mime = "image/png"
			}
			hdr := make(textproto.MIMEHeader)
			hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image[]"; filename="input_%d.%s"`, idx, imageExtensionForMime(mime)))
			hdr.Set("Content-Type", mime)
			part, partErr := mw.CreatePart(hdr)
			if partErr != nil {
				continue
			}
			_, _ = part.Write(raw)
		}
		_ = mw.Close()
		editsPath := "/v1/images/edits"
		if !contains(eps, "/v1/images/edits") && contains(eps, "/images/edits") {
			editsPath = "/images/edits"
		}
		resp, err = a.copilotMultipart(r.Context(), editsPath, mw.FormDataContentType(), buf.Bytes())
	} else {
		genPath := "/v1/images/generations"
		if !contains(eps, "/v1/images/generations") && contains(eps, "/images/generations") {
			genPath = "/images/generations"
		}
		payload := object{
			"model":         modelID,
			"prompt":        prompt,
			"n":             1,
			"size":          size,
			"output_format": "png",
		}
		resp, err = a.copilot(r.Context(), http.MethodPost, genPath, jsonBytesRaw(payload))
	}
	if err != nil {
		writeGeminiError(w, http.StatusBadGateway, "Copilot image generation failed: "+err.Error())
		return
	}
	rawBody, err := readResponse(resp, 64<<20)
	if err != nil {
		writeGeminiError(w, http.StatusBadGateway, "failed to read Copilot image generation response: "+err.Error())
		return
	}
	if resp.StatusCode >= 400 {
		msg := extractProxyErrorMessage(string(rawBody))
		if msg == "" {
			msg = fmt.Sprintf("Copilot image generation returned HTTP %d", resp.StatusCode)
		}
		writeGeminiError(w, resp.StatusCode, msg)
		return
	}

	var parsed struct {
		OutputFormat string `json:"output_format"`
		Data         []struct {
			B64JSON       string `json:"b64_json"`
			RevisedPrompt string `json:"revised_prompt"`
		} `json:"data"`
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		writeGeminiError(w, http.StatusBadGateway, "failed to decode Copilot image response: "+err.Error())
		return
	}

	mimeType := mimeForOutputFormat(parsed.OutputFormat)
	var parts []geminiPart
	for _, item := range parsed.Data {
		if strings.TrimSpace(item.B64JSON) != "" {
			parts = append(parts, geminiPart{
				InlineData: &geminiBlob{
					MimeType: mimeType,
					Data:     strings.TrimSpace(item.B64JSON),
				},
			})
		}
	}
	if len(parts) == 0 {
		writeGeminiError(w, http.StatusBadGateway, "no image generated in Copilot response")
		return
	}

	var usageMeta *geminiUsageMetadata
	if parsed.Usage != nil {
		usageMeta = &geminiUsageMetadata{
			PromptTokenCount:     parsed.Usage.InputTokens,
			CandidatesTokenCount: parsed.Usage.OutputTokens,
			TotalTokenCount:      parsed.Usage.TotalTokens,
		}
	}
	gResp := &geminiResponse{
		ModelVersion: modelID,
		Candidates: []geminiCandidate{{
			Index:        0,
			FinishReason: "STOP",
			Content: &geminiContent{
				Role:  "model",
				Parts: parts,
			},
		}},
		UsageMetadata: usageMeta,
	}

	var out any = gResp
	if wrapCloudCode {
		out = object{"response": gResp}
	}

	if !isStream {
		respond(w, http.StatusOK, out)
		return
	}
	b, err := json.Marshal(out)
	if err != nil {
		writeGeminiError(w, http.StatusInternalServerError, "failed to encode image response")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
	if wantSSE {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	} else {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("["))
		_, _ = w.Write(b)
		_, _ = w.Write([]byte("]"))
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
