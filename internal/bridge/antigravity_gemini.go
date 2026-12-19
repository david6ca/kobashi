package bridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
)

type geminiRequest struct {
	Contents          []geminiContent   `json:"contents"`
	SystemInstruction *geminiContent    `json:"systemInstruction,omitempty"`
	SystemSnake       *geminiContent    `json:"system_instruction,omitempty"`
	Tools             []geminiTool      `json:"tools,omitempty"`
	ToolConfig        *geminiToolConfig `json:"toolConfig,omitempty"`
	GenerationConfig  *geminiGenConfig  `json:"generationConfig,omitempty"`
}

func (r *geminiRequest) effectiveSystem() *geminiContent {
	if r.SystemInstruction != nil {
		return r.SystemInstruction
	}
	return r.SystemSnake
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	InlineData       *geminiBlob             `json:"inlineData,omitempty"`
	InlineDataSnake  *geminiBlob             `json:"inline_data,omitempty"`
	FileData         *geminiFileData         `json:"fileData,omitempty"`
	FileDataSnake    *geminiFileData         `json:"file_data,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

func (p *geminiPart) effectiveInlineData() *geminiBlob {
	if p == nil {
		return nil
	}
	if p.InlineData != nil {
		return p.InlineData
	}
	return p.InlineDataSnake
}

func (p *geminiPart) effectiveFileData() *geminiFileData {
	if p == nil {
		return nil
	}
	if p.FileData != nil {
		return p.FileData
	}
	return p.FileDataSnake
}

type geminiBlob struct {
	MimeType      string `json:"mimeType,omitempty"`
	MimeTypeSnake string `json:"mime_type,omitempty"`
	Data          string `json:"data,omitempty"`
}

func (b *geminiBlob) effectiveMimeType() string {
	if b == nil {
		return ""
	}
	if strings.TrimSpace(b.MimeType) != "" {
		return strings.TrimSpace(b.MimeType)
	}
	return strings.TrimSpace(b.MimeTypeSnake)
}

type geminiFileData struct {
	MimeType      string `json:"mimeType,omitempty"`
	MimeTypeSnake string `json:"mime_type,omitempty"`
	FileURI       string `json:"fileUri,omitempty"`
	FileURISnake  string `json:"file_uri,omitempty"`
}

func (f *geminiFileData) effectiveMimeType() string {
	if f == nil {
		return ""
	}
	if strings.TrimSpace(f.MimeType) != "" {
		return strings.TrimSpace(f.MimeType)
	}
	return strings.TrimSpace(f.MimeTypeSnake)
}

func (f *geminiFileData) effectiveFileURI() string {
	if f == nil {
		return ""
	}
	if strings.TrimSpace(f.FileURI) != "" {
		return strings.TrimSpace(f.FileURI)
	}
	return strings.TrimSpace(f.FileURISnake)
}

type geminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type geminiFunctionResponsePart struct {
	InlineData      *geminiBlob     `json:"inlineData,omitempty"`
	InlineDataSnake *geminiBlob     `json:"inline_data,omitempty"`
	FileData        *geminiFileData `json:"fileData,omitempty"`
	FileDataSnake   *geminiFileData `json:"file_data,omitempty"`
}

func (p *geminiFunctionResponsePart) effectiveInlineData() *geminiBlob {
	if p == nil {
		return nil
	}
	if p.InlineData != nil {
		return p.InlineData
	}
	return p.InlineDataSnake
}

func (p *geminiFunctionResponsePart) effectiveFileData() *geminiFileData {
	if p == nil {
		return nil
	}
	if p.FileData != nil {
		return p.FileData
	}
	return p.FileDataSnake
}

type geminiFunctionResponse struct {
	ID       string                       `json:"id,omitempty"`
	Name     string                       `json:"name"`
	Response any                          `json:"response"`
	Parts    []geminiFunctionResponsePart `json:"parts,omitempty"`
}

type geminiTool struct {
	FunctionDeclarations []geminiFunctionDecl `json:"functionDeclarations,omitempty"`
}

type geminiFunctionDecl struct {
	Name                 string `json:"name"`
	Description          string `json:"description,omitempty"`
	Parameters           object `json:"parameters,omitempty"`
	ParametersJsonSchema object `json:"parametersJsonSchema,omitempty"`
}

func (f *geminiFunctionDecl) effectiveParameters() object {
	if len(f.ParametersJsonSchema) > 0 {
		return clone(f.ParametersJsonSchema)
	}
	if len(f.Parameters) > 0 {
		return clone(f.Parameters)
	}
	return nil
}

type geminiToolConfig struct {
	FunctionCallingConfig *geminiFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

type geminiFunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"`
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type geminiGenConfig struct {
	Temperature        *float64              `json:"temperature,omitempty"`
	TopP               *float64              `json:"topP,omitempty"`
	MaxOutputTokens    int                   `json:"maxOutputTokens,omitempty"`
	StopSequences      []string              `json:"stopSequences,omitempty"`
	ThinkingConfig     *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
	ResponseModalities []string              `json:"responseModalities,omitempty"`
	ImageConfig        *geminiImageConfig    `json:"imageConfig,omitempty"`
}

type geminiThinkingConfig struct {
	ThinkingLevel  string `json:"thinkingLevel,omitempty"`
	ThinkingBudget int    `json:"thinkingBudget,omitempty"`
}

type geminiResponse struct {
	ResponseID    string               `json:"responseId,omitempty"`
	ModelVersion  string               `json:"modelVersion,omitempty"`
	Candidates    []geminiCandidate    `json:"candidates,omitempty"`
	UsageMetadata *geminiUsageMetadata `json:"usageMetadata,omitempty"`
}

type geminiCandidate struct {
	Index        int            `json:"index"`
	Content      *geminiContent `json:"content,omitempty"`
	FinishReason string         `json:"finishReason,omitempty"`
}

type geminiUsageMetadata struct {
	PromptTokenCount        int `json:"promptTokenCount,omitempty"`
	CandidatesTokenCount    int `json:"candidatesTokenCount,omitempty"`
	TotalTokenCount         int `json:"totalTokenCount,omitempty"`
	CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`
}

func parseGeminiActionPath(path string) (model string, action string, ok bool) {
	p := strings.TrimPrefix(path, "/")
	idx := strings.LastIndex(p, "models/")
	if idx < 0 {
		return "", "", false
	}
	rest := p[idx+len("models/"):]
	colon := strings.LastIndex(rest, ":")
	if colon <= 0 || colon == len(rest)-1 {
		return "", "", false
	}
	model = strings.TrimSpace(rest[:colon])
	action = strings.TrimSpace(rest[colon+1:])
	switch action {
	case "generateContent", "streamGenerateContent", "countTokens":
		return model, action, true
	default:
		return "", "", false
	}
}

func isAntigravityGeminiListPath(path string) bool {
	return path == "/v1beta/models" || path == "/v1beta/models/"
}

func isAntigravityGeminiPath(path string) bool {
	if isAntigravityGeminiListPath(path) {
		return true
	}
	_, _, ok := parseGeminiActionPath(path)
	return ok
}

func writeGeminiError(w http.ResponseWriter, status int, message string) {
	respond(w, status, object{
		"error": object{
			"code":    status,
			"message": message,
			"status":  http.StatusText(status),
		},
	})
}

func extractProxyErrorMessage(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var doc object
	if json.Unmarshal([]byte(trimmed), &doc) == nil {
		if detail := parseError(doc); detail != nil {
			if msg := strings.TrimSpace(str(detail["message"])); msg != "" {
				return msg
			}
		}
		if msg := strings.TrimSpace(str(doc["error"])); msg != "" {
			return msg
		}
	}
	return trimmed
}

func (a *App) handleAntigravityGemini(w http.ResponseWriter, r *http.Request) {
	a.handleGeminiFor(w, r, antigravityClient)
}

func (a *App) handleGeminiFor(w http.ResponseWriter, r *http.Request, client inferenceClient) {
	state := a.snapshot()
	enabled := false
	switch client {
	case antigravityClient:
		enabled = state.Antigravity
	case freefallClient:
		enabled = state.Freefall
	}
	if !state.active() || !enabled {
		writeGeminiError(w, http.StatusUnauthorized, string(client)+" bridge not active")
		return
	}

	if r.Method == http.MethodGet && isAntigravityGeminiListPath(r.URL.Path) {
		var models []object
		var err error
		if client == freefallClient {
			models, err = a.freefallCatalog(r.Context())
		} else {
			models, err = a.antigravityCatalog(r.Context())
		}
		if err != nil {
			writeGeminiError(w, http.StatusBadGateway, err.Error())
			return
		}
		out := make([]object, 0, len(models))
		if client == freefallClient {
			for _, model := range models {
				id := str(model["id"])
				name := str(model["name"])
				if name == "" {
					name = id
				}
				maxTok := int(number(nested(model, "capabilities", "limits", "max_context_window_tokens")))
				if maxTok <= 0 {
					maxTok = 200000
				}
				maxOut := int(number(nested(model, "capabilities", "limits", "max_output_tokens")))
				if maxOut <= 0 {
					maxOut = 65536
				}
				out = append(out, object{
					"name":                       "models/" + id,
					"displayName":                name,
					"inputTokenLimit":            maxTok,
					"outputTokenLimit":           maxOut,
					"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent", "countTokens"},
				})
			}
		} else {
			for _, choice := range antigravityModelChoices(models) {
				maxTok := int(number(nested(choice.model, "capabilities", "limits", "max_context_window_tokens")))
				if maxTok <= 0 {
					maxTok = 200000
				}
				maxOut := int(number(nested(choice.model, "capabilities", "limits", "max_output_tokens")))
				if maxOut <= 0 {
					maxOut = 65536
				}
				out = append(out, object{
					"name":                       "models/" + choice.id,
					"displayName":                choice.name,
					"inputTokenLimit":            maxTok,
					"outputTokenLimit":           maxOut,
					"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent", "countTokens"},
				})
			}
		}
		respond(w, http.StatusOK, object{"models": out})
		return
	}

	if r.Method != http.MethodPost {
		writeGeminiError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	requestedModel, action, ok := parseGeminiActionPath(r.URL.Path)
	if !ok {
		writeGeminiError(w, http.StatusNotFound, "unsupported Gemini endpoint: "+r.URL.Path)
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 256<<20+1))
	if err != nil {
		writeGeminiError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	if len(rawBody) > 256<<20 {
		writeGeminiError(w, http.StatusRequestEntityTooLarge, "Request exceeds 256 MiB")
		return
	}

	var gReq geminiRequest
	if err := json.Unmarshal(rawBody, &gReq); err != nil {
		writeGeminiError(w, http.StatusBadRequest, "invalid Gemini JSON request: "+err.Error())
		return
	}

	if action == "countTokens" {
		respond(w, http.StatusOK, object{"totalTokens": estimateGeminiTokens(&gReq)})
		return
	}

	isStream := action == "streamGenerateContent"
	wantSSE := strings.EqualFold(r.URL.Query().Get("alt"), "sse") ||
		(isStream && strings.Contains(r.Header.Get("Accept"), "text/event-stream"))

	if client == antigravityClient && isAntigravityImageGenerationRequest(requestedModel, &gReq) {
		if imgModel, err := a.selectAntigravityImageModel(r.Context()); err == nil && imgModel != nil {
			a.serveAntigravityImageGeneration(w, r, &gReq, imgModel, requestedModel, isStream, wantSSE, false)
			return
		}
	}

	a.serveGeminiRequestFor(w, r, &gReq, requestedModel, isStream, wantSSE, false, client)
}

func (a *App) serveAntigravityGeminiRequest(w http.ResponseWriter, r *http.Request, gReq *geminiRequest, requestedModel string, isStream, wantSSE, wrapCloudCode bool) {
	a.serveGeminiRequestFor(w, r, gReq, requestedModel, isStream, wantSSE, wrapCloudCode, antigravityClient)
}

func (a *App) serveGeminiRequestFor(w http.ResponseWriter, r *http.Request, gReq *geminiRequest, requestedModel string, isStream, wantSSE, wrapCloudCode bool, client inferenceClient) {
	openAIBody := geminiRequestToOpenAI(gReq, requestedModel, isStream)
	syntheticReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(jsonBytesRaw(openAIBody))).WithContext(r.Context())
	syntheticReq.Header.Set("Content-Type", "application/json")
	if isStream {
		syntheticReq.Header.Set("Accept", "text/event-stream")
	}

	wrapResp := func(resp *geminiResponse) any {
		if wrapCloudCode {
			return object{"response": resp}
		}
		return resp
	}

	if !isStream {
		rec := httptest.NewRecorder()
		a.openAIFor(rec, syntheticReq, client)
		if rec.Code >= 400 {
			writeGeminiError(w, rec.Code, extractProxyErrorMessage(rec.Body.String()))
			return
		}
		var oResp openAIChatResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &oResp); err != nil {
			writeGeminiError(w, http.StatusBadGateway, "failed to decode upstream response: "+err.Error())
			return
		}
		respond(w, http.StatusOK, wrapResp(openAIUnaryToGemini(&oResp, requestedModel)))
		return
	}

	// Stream via pipe so OpenAI SSE chunks are translated to Gemini SSE / JSON array incrementally.
	pr, pw := io.Pipe()
	statusCh := make(chan int, 1)
	errBodyCh := make(chan string, 1)

	go func() {
		sw := &pipeResponseWriter{
			header:    make(http.Header),
			pw:        pw,
			statusCh:  statusCh,
			errBodyCh: errBodyCh,
		}
		a.openAIFor(sw, syntheticReq, client)
		sw.finish()
	}()

	status := <-statusCh
	if status >= 400 {
		errMsg := <-errBodyCh
		_ = pr.Close()
		writeGeminiError(w, status, extractProxyErrorMessage(errMsg))
		return
	}
	defer pr.Close()

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	if wantSSE {
		w.Header().Set("Content-Type", "text/event-stream")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(http.StatusOK)

	arrayStarted := false
	if !wantSSE {
		_, _ = io.WriteString(w, "[")
	}

	_ = streamOpenAIToGemini(pr, requestedModel, func(chunk *geminiResponse) error {
		b, err := json.Marshal(wrapResp(chunk))
		if err != nil {
			return err
		}
		if wantSSE {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return err
			}
		} else {
			if arrayStarted {
				if _, err := io.WriteString(w, ",\n"); err != nil {
					return err
				}
			}
			arrayStarted = true
			if _, err := w.Write(b); err != nil {
				return err
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	})

	if !wantSSE {
		_, _ = io.WriteString(w, "]")
		if flusher != nil {
			flusher.Flush()
		}
	}
}

type pipeResponseWriter struct {
	header    http.Header
	pw        *io.PipeWriter
	statusCh  chan int
	errBodyCh chan string
	wroteHdr  bool
	status    int
	errBuf    bytes.Buffer
}

func (p *pipeResponseWriter) Header() http.Header { return p.header }

func (p *pipeResponseWriter) WriteHeader(code int) {
	if p.wroteHdr {
		return
	}
	p.wroteHdr = true
	p.status = code
	p.statusCh <- code
}

func (p *pipeResponseWriter) Write(b []byte) (int, error) {
	if !p.wroteHdr {
		p.WriteHeader(http.StatusOK)
	}
	if p.status >= 400 {
		return p.errBuf.Write(b)
	}
	return p.pw.Write(b)
}

func (p *pipeResponseWriter) Flush() {}

func (p *pipeResponseWriter) finish() {
	if !p.wroteHdr {
		p.WriteHeader(http.StatusOK)
	}
	if p.status >= 400 {
		p.errBodyCh <- p.errBuf.String()
	}
	_ = p.pw.Close()
}

func estimateGeminiTokens(req *geminiRequest) int {
	chars := 0
	if sys := req.effectiveSystem(); sys != nil {
		for _, p := range sys.Parts {
			chars += len(p.Text)
		}
	}
	for _, c := range req.Contents {
		for _, p := range c.Parts {
			chars += len(p.Text)
			if p.FunctionCall != nil {
				chars += len(p.FunctionCall.Name) + len(jsonBytes(p.FunctionCall.Args))
			}
			if p.FunctionResponse != nil {
				chars += len(p.FunctionResponse.Name) + len(jsonBytes(p.FunctionResponse.Response))
			}
		}
	}
	if chars <= 0 {
		return 1
	}
	return max(1, chars/4)
}

func geminiRequestToOpenAI(req *geminiRequest, requestedModel string, stream bool) object {
	out := object{
		"model":  requestedModel,
		"stream": stream,
	}
	if stream {
		out["stream_options"] = object{"include_usage": true}
	}

	messages := []any{}
	if sys := req.effectiveSystem(); sys != nil {
		var texts []string
		for _, p := range sys.Parts {
			if strings.TrimSpace(p.Text) != "" {
				texts = append(texts, p.Text)
			}
		}
		if len(texts) > 0 {
			messages = append(messages, object{
				"role":    "system",
				"content": strings.Join(texts, "\n\n"),
			})
		}
	}

	pendingCalls := map[string][]string{}
	callSeq := 0
	for msgIdx, c := range req.Contents {
		role := "user"
		if strings.EqualFold(c.Role, "model") || strings.EqualFold(c.Role, "assistant") {
			role = "assistant"
		}
		var textParts []string
		var multiParts []any
		var toolCalls []any
		var toolMsgs []any
		var toolMedia []any
		hasMedia := false

		for partIdx, p := range c.Parts {
			switch {
			case p.Thought:
				continue
			case p.FunctionCall != nil:
				callSeq++
				cid := strings.TrimSpace(p.FunctionCall.ID)
				if cid == "" {
					cid = fmt.Sprintf("call_%d_%d_%d", msgIdx, partIdx, callSeq)
				}
				pendingCalls[p.FunctionCall.Name] = append(pendingCalls[p.FunctionCall.Name], cid)
				argBytes, _ := json.Marshal(p.FunctionCall.Args)
				if len(argBytes) == 0 || string(argBytes) == "null" {
					argBytes = []byte("{}")
				}
				toolCalls = append(toolCalls, object{
					"id":   cid,
					"type": "function",
					"function": object{
						"name":      p.FunctionCall.Name,
						"arguments": string(argBytes),
					},
				})
			case p.FunctionResponse != nil:
				cid := strings.TrimSpace(p.FunctionResponse.ID)
				if cid == "" {
					q := pendingCalls[p.FunctionResponse.Name]
					if len(q) > 0 {
						cid = q[0]
						pendingCalls[p.FunctionResponse.Name] = q[1:]
					} else {
						callSeq++
						cid = fmt.Sprintf("call_%d_%d_%d", msgIdx, partIdx, callSeq)
					}
				}
				contentText := serializeGeminiToolResponse(p.FunctionResponse.Response)
				addedToolImages := 0
				for _, rp := range p.FunctionResponse.Parts {
					if blob := rp.effectiveInlineData(); blob != nil {
						mime := blob.effectiveMimeType()
						data := strings.TrimSpace(blob.Data)
						if strings.HasPrefix(strings.ToLower(mime), "image/") && data != "" {
							toolMedia = append(toolMedia, object{
								"type": "image_url",
								"image_url": object{
									"url": fmt.Sprintf("data:%s;base64,%s", mime, data),
								},
							})
							addedToolImages++
						} else if mime != "" {
							note := fmt.Sprintf("[Attached inline media (%s)]", mime)
							if contentText != "" {
								contentText += "\n" + note
							} else {
								contentText = note
							}
						}
					} else if fd := rp.effectiveFileData(); fd != nil {
						mime := fd.effectiveMimeType()
						uri := fd.effectiveFileURI()
						if uri == "" {
							continue
						}
						if strings.HasPrefix(strings.ToLower(mime), "image/") {
							toolMedia = append(toolMedia, object{
								"type":      "image_url",
								"image_url": object{"url": uri},
							})
							addedToolImages++
						} else {
							note := fmt.Sprintf("[Attached file (%s): %s]", mime, uri)
							if contentText != "" {
								contentText += "\n" + note
							} else {
								contentText = note
							}
						}
					}
				}
				if strings.TrimSpace(contentText) == "" && addedToolImages > 0 {
					contentText = "[image returned by tool — see attached image below]"
				}
				toolMsgs = append(toolMsgs, object{
					"role":         "tool",
					"tool_call_id": cid,
					"name":         p.FunctionResponse.Name,
					"content":      contentText,
				})
			case p.effectiveInlineData() != nil && strings.HasPrefix(strings.ToLower(p.effectiveInlineData().effectiveMimeType()), "image/") && strings.TrimSpace(p.effectiveInlineData().Data) != "":
				blob := p.effectiveInlineData()
				hasMedia = true
				multiParts = append(multiParts, object{
					"type": "image_url",
					"image_url": object{
						"url": fmt.Sprintf("data:%s;base64,%s", blob.effectiveMimeType(), strings.TrimSpace(blob.Data)),
					},
				})
			case p.effectiveInlineData() != nil:
				note := fmt.Sprintf("[Attached inline media (%s)]", p.effectiveInlineData().effectiveMimeType())
				textParts = append(textParts, note)
				multiParts = append(multiParts, object{"type": "text", "text": note})
			case p.effectiveFileData() != nil && p.effectiveFileData().effectiveFileURI() != "":
				fd := p.effectiveFileData()
				mime := fd.effectiveMimeType()
				uri := fd.effectiveFileURI()
				if strings.HasPrefix(strings.ToLower(mime), "image/") {
					hasMedia = true
					multiParts = append(multiParts, object{
						"type":      "image_url",
						"image_url": object{"url": uri},
					})
				} else {
					note := fmt.Sprintf("[Attached file (%s): %s]", mime, uri)
					textParts = append(textParts, note)
					multiParts = append(multiParts, object{"type": "text", "text": note})
				}
			case p.Text != "":
				textParts = append(textParts, p.Text)
				multiParts = append(multiParts, object{"type": "text", "text": p.Text})
			}
		}

		if len(toolCalls) > 0 {
			msg := object{"role": "assistant", "tool_calls": toolCalls}
			if len(textParts) > 0 {
				msg["content"] = strings.Join(textParts, "\n")
			}
			messages = append(messages, msg)
		}
		if len(toolMsgs) > 0 {
			messages = append(messages, toolMsgs...)
			followUp := append([]any{}, multiParts...)
			followUp = append(followUp, toolMedia...)
			if len(followUp) > 0 {
				if hasMedia || len(toolMedia) > 0 {
					messages = append(messages, object{"role": "user", "content": followUp})
				} else if len(textParts) > 0 {
					messages = append(messages, object{"role": "user", "content": strings.Join(textParts, "\n")})
				}
			}
		} else if len(toolCalls) == 0 {
			if hasMedia {
				messages = append(messages, object{"role": role, "content": multiParts})
			} else if len(textParts) > 0 {
				messages = append(messages, object{"role": role, "content": strings.Join(textParts, "\n")})
			}
		}
	}
	out["messages"] = messages

	toolChoiceNone := false
	var desiredToolChoice any
	if req.ToolConfig != nil && req.ToolConfig.FunctionCallingConfig != nil {
		switch strings.ToUpper(strings.TrimSpace(req.ToolConfig.FunctionCallingConfig.Mode)) {
		case "NONE":
			toolChoiceNone = true
			desiredToolChoice = "none"
		case "ANY":
			allowed := req.ToolConfig.FunctionCallingConfig.AllowedFunctionNames
			if len(allowed) == 1 {
				desiredToolChoice = object{"type": "function", "function": object{"name": allowed[0]}}
			} else {
				desiredToolChoice = "required"
			}
		case "AUTO":
			desiredToolChoice = "auto"
		}
	}

	if !toolChoiceNone {
		tools := []any{}
		for _, t := range req.Tools {
			for _, fn := range t.FunctionDeclarations {
				if strings.TrimSpace(fn.Name) == "" {
					continue
				}
				params := fn.effectiveParameters()
				if params == nil {
					params = object{"type": "object", "properties": object{}}
				}
				tools = append(tools, object{
					"type": "function",
					"function": object{
						"name":        fn.Name,
						"description": fn.Description,
						"parameters":  params,
					},
				})
			}
		}
		if len(tools) > 0 {
			out["tools"] = tools
			if desiredToolChoice != nil {
				out["tool_choice"] = desiredToolChoice
			}
		}
	}

	if req.GenerationConfig != nil {
		if req.GenerationConfig.MaxOutputTokens > 0 {
			out["max_completion_tokens"] = req.GenerationConfig.MaxOutputTokens
		}
		if req.GenerationConfig.Temperature != nil {
			out["temperature"] = *req.GenerationConfig.Temperature
		}
		if req.GenerationConfig.TopP != nil {
			out["top_p"] = *req.GenerationConfig.TopP
		}
		if len(req.GenerationConfig.StopSequences) > 0 {
			out["stop"] = req.GenerationConfig.StopSequences
		}
		if req.GenerationConfig.ThinkingConfig != nil {
			if lvl := strings.ToLower(strings.TrimSpace(req.GenerationConfig.ThinkingConfig.ThinkingLevel)); lvl != "" && lvl != "off" {
				out["reasoning_effort"] = lvl
			}
		}
	}

	return out
}

func serializeGeminiToolResponse(resp any) string {
	if resp == nil {
		return ""
	}
	if s, ok := resp.(string); ok {
		return s
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return fmt.Sprint(resp)
	}
	return string(b)
}

type openAIChatResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Choices []struct {
		Index        int              `json:"index"`
		Message      *openAIChatMsg   `json:"message,omitempty"`
		Delta        *openAIChatMsg   `json:"delta,omitempty"`
		FinishReason string           `json:"finish_reason,omitempty"`
	} `json:"choices"`
	Usage *openAIChatUsage `json:"usage,omitempty"`
}

type openAIChatMsg struct {
	Role             string               `json:"role,omitempty"`
	Content          string               `json:"content,omitempty"`
	ReasoningContent string               `json:"reasoning_content,omitempty"`
	Reasoning        string               `json:"reasoning,omitempty"`
	ToolCalls        []openAIChatToolCall `json:"tool_calls,omitempty"`
}

type openAIChatToolCall struct {
	Index    *int `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type openAIChatUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	TotalTokens         int `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

func mapOpenAIFinishReasonToGemini(reason string) string {
	switch reason {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	default:
		return "STOP"
	}
}

func toGeminiUsageMetadata(u *openAIChatUsage) *geminiUsageMetadata {
	if u == nil {
		return nil
	}
	meta := &geminiUsageMetadata{
		PromptTokenCount:     u.PromptTokens,
		CandidatesTokenCount: u.CompletionTokens,
		TotalTokenCount:      u.TotalTokens,
	}
	if meta.TotalTokenCount == 0 {
		meta.TotalTokenCount = meta.PromptTokenCount + meta.CandidatesTokenCount
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		meta.CachedContentTokenCount = u.PromptTokensDetails.CachedTokens
	}
	return meta
}

func decodeGeminiToolArgs(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return map[string]any{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err == nil && m != nil {
		return m
	}
	return map[string]any{"raw": raw}
}

func openAIUnaryToGemini(resp *openAIChatResponse, modelLabel string) *geminiResponse {
	var parts []geminiPart
	finish := "STOP"
	if len(resp.Choices) > 0 {
		ch := resp.Choices[0]
		finish = mapOpenAIFinishReasonToGemini(ch.FinishReason)
		if ch.Message != nil {
			thought := ch.Message.ReasoningContent
			if thought == "" {
				thought = ch.Message.Reasoning
			}
			if thought != "" {
				parts = append(parts, geminiPart{Text: thought, Thought: true})
			}
			if ch.Message.Content != "" {
				parts = append(parts, geminiPart{Text: ch.Message.Content})
			}
			for _, tc := range ch.Message.ToolCalls {
				parts = append(parts, geminiPart{
					FunctionCall: &geminiFunctionCall{
						ID:   tc.ID,
						Name: tc.Function.Name,
						Args: decodeGeminiToolArgs(tc.Function.Arguments),
					},
				})
			}
		}
	}
	return &geminiResponse{
		ResponseID:   resp.ID,
		ModelVersion: modelLabel,
		Candidates: []geminiCandidate{{
			Index:        0,
			FinishReason: finish,
			Content:      &geminiContent{Role: "model", Parts: parts},
		}},
		UsageMetadata: toGeminiUsageMetadata(resp.Usage),
	}
}

func streamOpenAIToGemini(src io.Reader, modelLabel string, emit func(*geminiResponse) error) error {
	type accTool struct {
		id   string
		name string
		args strings.Builder
	}
	tools := map[int]*accTool{}
	var finishReason string
	var responseID string
	var usage *openAIChatUsage

	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		var ev openAIChatResponse
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		if ev.ID != "" {
			responseID = ev.ID
		}
		if ev.Usage != nil {
			usage = ev.Usage
		}
		if len(ev.Choices) == 0 {
			continue
		}
		ch := ev.Choices[0]
		if ch.FinishReason != "" {
			finishReason = ch.FinishReason
		}
		if ch.Delta == nil {
			continue
		}
		thought := ch.Delta.ReasoningContent
		if thought == "" {
			thought = ch.Delta.Reasoning
		}
		if thought != "" {
			if err := emit(&geminiResponse{
				ResponseID:   responseID,
				ModelVersion: modelLabel,
				Candidates: []geminiCandidate{{
					Index:   0,
					Content: &geminiContent{Role: "model", Parts: []geminiPart{{Text: thought, Thought: true}}},
				}},
			}); err != nil {
				return err
			}
		}
		if ch.Delta.Content != "" {
			if err := emit(&geminiResponse{
				ResponseID:   responseID,
				ModelVersion: modelLabel,
				Candidates: []geminiCandidate{{
					Index:   0,
					Content: &geminiContent{Role: "model", Parts: []geminiPart{{Text: ch.Delta.Content}}},
				}},
			}); err != nil {
				return err
			}
		}
		for i, tc := range ch.Delta.ToolCalls {
			idx := i
			if tc.Index != nil {
				idx = *tc.Index
			}
			at, ok := tools[idx]
			if !ok {
				at = &accTool{}
				tools[idx] = at
			}
			if tc.ID != "" {
				at.id = tc.ID
			}
			if tc.Function.Name != "" {
				at.name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				at.args.WriteString(tc.Function.Arguments)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}

	indices := make([]int, 0, len(tools))
	for idx := range tools {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	for _, idx := range indices {
		at := tools[idx]
		if at == nil || at.name == "" {
			continue
		}
		if err := emit(&geminiResponse{
			ResponseID:   responseID,
			ModelVersion: modelLabel,
			Candidates: []geminiCandidate{{
				Index: 0,
				Content: &geminiContent{
					Role: "model",
					Parts: []geminiPart{{
						FunctionCall: &geminiFunctionCall{
							ID:   at.id,
							Name: at.name,
							Args: decodeGeminiToolArgs(at.args.String()),
						},
					}},
				},
			}},
		}); err != nil {
			return err
		}
	}

	return emit(&geminiResponse{
		ResponseID:   responseID,
		ModelVersion: modelLabel,
		Candidates: []geminiCandidate{{
			Index:        0,
			FinishReason: mapOpenAIFinishReasonToGemini(finishReason),
			Content:      &geminiContent{Role: "model", Parts: []geminiPart{}},
		}},
		UsageMetadata: toGeminiUsageMetadata(usage),
	})
}
