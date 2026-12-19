package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2/unstable"
)

var freefallManagedProviders = []string{
	"ollama",
	"openai-compatible",
	"openai",
	"anthropic",
	"gemini",
	"openrouter",
	"deepseek",
}

type freefallKeyRestore struct {
	Existed     bool   `json:"existed"`
	OriginalRaw string `json:"originalRaw,omitempty"`
	ManagedURL  string `json:"managedURL"`
}

type freefallRestore struct {
	Created        bool                          `json:"created"`
	HadBaseURLs    bool                          `json:"hadBaseURLs"`
	Keys           map[string]freefallKeyRestore `json:"keys,omitempty"`
}

func (a *App) freefallConfigPath() string {
	return filepath.Join(a.options.Home, ".config", "freefall", "config.toml")
}

func (a *App) freefallManagedURLs() map[string]string {
	v1 := a.FreefallURL()
	gemini := a.FreefallGeminiURL()
	return map[string]string{
		"ollama":            v1,
		"openai-compatible": v1,
		"openai":            v1,
		"anthropic":         v1,
		"gemini":            gemini,
		"openrouter":        v1,
		"deepseek":          v1,
	}
}

func (a *App) freefallJournal() (*freefallRestore, error) {
	data, err := readOptional(a.path("freefall-restore.json"))
	if err != nil || data == nil {
		return nil, err
	}
	var saved freefallRestore
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&saved) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("Invalid saved Freefall configuration")
	}
	if saved.Keys == nil {
		saved.Keys = map[string]freefallKeyRestore{}
	}
	return &saved, nil
}

type freefallBaseURLTable struct {
	headerRange textRange
	bodyRange   textRange
	assignments map[string]*freefallBaseURLAssignment
	order       []string
}

type freefallBaseURLAssignment struct {
	textRange
	key   string
	value string
}

func scanFreefallBaseURLs(body string) *freefallBaseURLTable {
	var parser unstable.Parser
	parser.Reset([]byte(body))
	var target *freefallBaseURLTable
	inBaseURLs := false
	for parser.NextExpression() {
		n := parser.Expression()
		keys := n.Key()
		if !keys.Next() {
			continue
		}
		first := keys.Node()
		start := strings.LastIndexByte(body[:first.Raw.Offset], '\n') + 1
		key := string(first.Data)
		if n.Kind != unstable.KeyValue {
			if inBaseURLs {
				target.bodyRange.end = start
				inBaseURLs = false
			}
			if n.Kind == unstable.Table && key == "base_urls" && keys.IsLast() {
				headerEnd := int(first.Raw.Offset + first.Raw.Length)
				if i := strings.IndexByte(body[headerEnd:], '\n'); i >= 0 {
					headerEnd += i + 1
				} else {
					headerEnd = len(body)
				}
				target = &freefallBaseURLTable{
					headerRange: textRange{start: start, end: headerEnd},
					bodyRange:   textRange{start: headerEnd, end: len(body)},
					assignments: map[string]*freefallBaseURLAssignment{},
				}
				inBaseURLs = true
			}
			continue
		}
		if !inBaseURLs || !keys.IsLast() {
			continue
		}
		end := int(n.Raw.Offset + n.Raw.Length)
		if i := strings.IndexByte(body[end:], '\n'); i >= 0 {
			end += i + 1
		} else {
			end = len(body)
		}
		a := &freefallBaseURLAssignment{
			textRange: textRange{start: start, end: end},
			key:       key,
		}
		if n.Value().Kind == unstable.String {
			a.value = string(n.Value().Data)
		}
		target.assignments[key] = a
		target.order = append(target.order, key)
	}
	return target
}

func formatFreefallAssignment(key, url, nl string) string {
	return fmt.Sprintf("%s = %s%s", key, string(jsonBytes(url)), nl)
}

func applyFreefallInject(source string, managed map[string]string, saved *freefallRestore) (string, error) {
	if source != "" {
		if err := validateCodexTOML([]byte(source)); err != nil {
			return "", fmt.Errorf("invalid Freefall config.toml: %w", err)
		}
	}
	bom, body, nl := sourceParts(source)
	table := scanFreefallBaseURLs(body)
	if saved.Keys == nil {
		saved.Keys = map[string]freefallKeyRestore{}
	}
	if len(saved.Keys) == 0 {
		saved.Created = source == ""
		saved.HadBaseURLs = table != nil
	}

	if table == nil {
		var block strings.Builder
		block.WriteString("[base_urls]")
		block.WriteString(nl)
		for _, key := range freefallManagedProviders {
			url := managed[key]
			if _, ok := saved.Keys[key]; !ok {
				saved.Keys[key] = freefallKeyRestore{Existed: false, ManagedURL: url}
			} else {
				rec := saved.Keys[key]
				rec.ManagedURL = url
				saved.Keys[key] = rec
			}
			block.WriteString(formatFreefallAssignment(key, url, nl))
		}
		out := body
		if strings.TrimSpace(out) != "" {
			if !strings.HasSuffix(out, nl) {
				out += nl
			}
			if !strings.HasSuffix(out, nl+nl) {
				out += nl
			}
		} else {
			out = ""
		}
		out += block.String()
		if err := validateCodexTOML([]byte(bom + out)); err != nil {
			return "", err
		}
		return bom + out, nil
	}

	type textEdit struct {
		start, end  int
		replacement string
	}
	var edits []textEdit
	var toAppend strings.Builder
	for _, key := range freefallManagedProviders {
		url := managed[key]
		existing := table.assignments[key]
		if existing != nil {
			if _, recorded := saved.Keys[key]; !recorded {
				saved.Keys[key] = freefallKeyRestore{
					Existed:     true,
					OriginalRaw: body[existing.start:existing.end],
					ManagedURL:  url,
				}
			} else {
				rec := saved.Keys[key]
				rec.ManagedURL = url
				saved.Keys[key] = rec
			}
			if existing.value != url {
				edits = append(edits, textEdit{
					start:       existing.start,
					end:         existing.end,
					replacement: formatFreefallAssignment(key, url, nl),
				})
			}
		} else {
			if _, recorded := saved.Keys[key]; !recorded {
				saved.Keys[key] = freefallKeyRestore{
					Existed:    false,
					ManagedURL: url,
				}
			} else {
				rec := saved.Keys[key]
				rec.ManagedURL = url
				saved.Keys[key] = rec
			}
			toAppend.WriteString(formatFreefallAssignment(key, url, nl))
		}
	}

	if toAppend.Len() > 0 {
		insertAt := table.bodyRange.end
		// Insert before trailing blank lines belonging to the gap before the next section.
		for insertAt > table.headerRange.end {
			prev := insertAt - 1
			if body[prev] == '\n' {
				lineStart := strings.LastIndexByte(body[:prev], '\n') + 1
				if strings.TrimSpace(body[lineStart:insertAt]) == "" {
					insertAt = lineStart
					continue
				}
			}
			break
		}
		prefix := ""
		if insertAt > 0 && body[insertAt-1] != '\n' {
			prefix = nl
		}
		edits = append(edits, textEdit{
			start:       insertAt,
			end:         insertAt,
			replacement: prefix + toAppend.String(),
		})
	}

	if len(edits) == 0 {
		return source, nil
	}
	sort.Slice(edits, func(i, j int) bool {
		if edits[i].start != edits[j].start {
			return edits[i].start < edits[j].start
		}
		return edits[i].end < edits[j].end
	})
	var out strings.Builder
	cursor := 0
	for _, e := range edits {
		if e.start > cursor {
			out.WriteString(body[cursor:e.start])
		}
		out.WriteString(e.replacement)
		if e.end > cursor {
			cursor = e.end
		}
	}
	out.WriteString(body[cursor:])
	result := bom + out.String()
	if err := validateCodexTOML([]byte(result)); err != nil {
		return "", err
	}
	return result, nil
}

func applyFreefallRestore(source string, saved *freefallRestore) (string, bool, error) {
	if source == "" {
		return "", saved != nil && saved.Created, nil
	}
	if err := validateCodexTOML([]byte(source)); err != nil {
		return "", false, fmt.Errorf("invalid Freefall config.toml: %w", err)
	}
	bom, body, nl := sourceParts(source)
	table := scanFreefallBaseURLs(body)
	if table == nil {
		return source, false, nil
	}

	type textEdit struct {
		start, end  int
		replacement string
	}
	var edits []textEdit
	for key, rec := range saved.Keys {
		existing := table.assignments[key]
		if existing == nil {
			continue
		}
		// Preserve user edits if they changed the key away from Kobashi's managed URL.
		if existing.value != rec.ManagedURL {
			continue
		}
		if rec.Existed {
			orig := strings.TrimRight(rec.OriginalRaw, "\r\n") + nl
			edits = append(edits, textEdit{
				start:       existing.start,
				end:         existing.end,
				replacement: orig,
			})
		} else {
			edits = append(edits, textEdit{
				start:       existing.start,
				end:         existing.end,
				replacement: "",
			})
		}
	}

	nextBody := body
	if len(edits) > 0 {
		sort.Slice(edits, func(i, j int) bool {
			if edits[i].start != edits[j].start {
				return edits[i].start < edits[j].start
			}
			return edits[i].end < edits[j].end
		})
		var out strings.Builder
		cursor := 0
		for _, e := range edits {
			if e.start > cursor {
				out.WriteString(body[cursor:e.start])
			}
			out.WriteString(e.replacement)
			if e.end > cursor {
				cursor = e.end
			}
		}
		out.WriteString(body[cursor:])
		nextBody = out.String()
	}

	// If Kobashi created [base_urls] and it now has no remaining keys or comments, remove the empty section header.
	if !saved.HadBaseURLs {
		if after := scanFreefallBaseURLs(nextBody); after != nil && len(after.assignments) == 0 &&
			strings.TrimSpace(nextBody[after.bodyRange.start:after.bodyRange.end]) == "" {
			start := after.headerRange.start
			// Trim preceding blank line(s) that separated the appended table.
			for start > 0 {
				prevNL := strings.LastIndexByte(nextBody[:start-1], '\n')
				lineStart := prevNL + 1
				if strings.TrimSpace(nextBody[lineStart:start]) == "" {
					start = lineStart
					continue
				}
				break
			}
			nextBody = nextBody[:start] + nextBody[after.bodyRange.end:]
			if strings.TrimSpace(nextBody) != "" && !strings.HasSuffix(nextBody, nl) {
				nextBody += nl
			}
		}
	}

	if saved.Created && strings.TrimSpace(nextBody) == "" {
		return "", true, nil
	}
	result := bom + nextBody
	if err := validateCodexTOML([]byte(result)); err != nil {
		return "", false, err
	}
	return result, false, nil
}

func (a *App) injectFreefall() error {
	if err := acquireClientAccess(a.options.Home, "freefall"); err != nil {
		return err
	}
	saved, err := a.freefallJournal()
	if err != nil {
		return err
	}
	if saved == nil {
		saved = &freefallRestore{Keys: map[string]freefallKeyRestore{}}
	}
	previousJournal := jsonBytes(saved)

	path := a.freefallConfigPath()
	raw, err := readOptional(path)
	if err != nil {
		return err
	}
	updated, err := applyFreefallInject(string(raw), a.freefallManagedURLs(), saved)
	if err != nil {
		return err
	}

	// Journal before mutating config.toml so cleanup remains possible after a failure.
	if !bytes.Equal(previousJournal, jsonBytes(saved)) || raw == nil {
		if err := writeJSON(a.path("freefall-restore.json"), saved); err != nil {
			return err
		}
	}
	if raw == nil || string(raw) != updated {
		if err := writeAtomic(path, []byte(updated)); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) restoreFreefall() error {
	saved, err := a.freefallJournal()
	if err != nil || saved == nil {
		return err
	}
	if err = acquireClientAccess(a.options.Home, "freefall"); err != nil {
		return err
	}
	path := a.freefallConfigPath()
	raw, err := readOptional(path)
	if err != nil {
		return err
	}
	if raw != nil {
		restored, removeFile, err := applyFreefallRestore(string(raw), saved)
		if err != nil {
			return err
		}
		if removeFile {
			if err := removeOptional(path); err != nil {
				return err
			}
		} else if string(raw) != restored {
			if err := writeAtomic(path, []byte(restored)); err != nil {
				return err
			}
		}
	}
	return removeOptional(a.path("freefall-restore.json"))
}

func (a *App) toggleFreefall() error {
	previous := a.snapshot()
	if !previous.active() {
		return errors.New("not connected")
	}
	next := previous
	next.Freefall = !previous.Freefall
	if next.Freefall {
		if err := a.injectFreefall(); err != nil {
			return errors.Join(err, a.restoreFreefall())
		}
	} else if err := a.restoreFreefall(); err != nil {
		return err
	}
	if err := writeJSON(a.path("session.json"), next); err != nil {
		if next.Freefall {
			return errors.Join(err, a.restoreFreefall())
		}
		return errors.Join(err, a.injectFreefall())
	}
	a.mu.Lock()
	a.state = next
	a.mu.Unlock()
	return nil
}

func (a *App) freefallCatalog(ctx context.Context) ([]object, error) {
	raw, err := a.discover(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("Freefall model discovery: %w", err)
	}
	seen := map[string]bool{}
	models := []object{}
	for _, model := range raw {
		id := str(model["id"])
		policy, kind := str(nested(model, "policy", "state")), str(nested(model, "capabilities", "type"))
		endpoints := stringsOf(model["supported_endpoints"])
		if id == "" || seen[id] || internalModelPattern.MatchString(id+" "+str(model["name"])+" "+str(model["description"])) ||
			(policy != "" && policy != "enabled") || (kind != "" && kind != "chat") || model["model_picker_enabled"] == false ||
			(!contains(endpoints, "/chat/completions") && !contains(endpoints, "/responses")) {
			continue
		}
		seen[id] = true
		models = append(models, model)
	}
	sort.SliceStable(models, func(i, j int) bool { return modelLess(str(models[i]["id"]), str(models[j]["id"])) })
	return models, nil
}

func resolveFreefallModel(models []object, requested string) (object, string) {
	return resolveAntigravityModel(models, strings.TrimSpace(requested))
}

func resolveFreefallAnthropicModel(raw []object, requested string) (object, string) {
	trimmed := strings.TrimSpace(requested)
	if chosen, effort := resolveAntigravityModel(raw, trimmed); chosen != nil {
		return chosen, effort
	}
	// Accept Anthropic hyphenated version aliases (e.g. claude-sonnet-4-6 -> claude-sonnet-4.6)
	// ONLY when they map to an exact model present in the catalog.
	for _, m := range claudeModels(raw) {
		if m["id"] == trimmed || m["copilot"] == trimmed {
			target := str(m["copilot"])
			for _, model := range raw {
				if str(model["id"]) == target {
					return model, ""
				}
			}
		}
	}
	return nil, ""
}

func sanitizeFreefallReasoningEffort(body object, chosen object) {
	effort := strings.ToLower(strings.TrimSpace(str(body["reasoning_effort"])))
	if effort == "" {
		return
	}
	supported := efforts(chosen)
	if contains(supported, effort) {
		body["reasoning_effort"] = effort
		return
	}
	if effort == "none" || len(supported) == 0 {
		delete(body, "reasoning_effort")
		return
	}
	body["reasoning_effort"] = chooseValue("reasoning.effort", effort, supported)
}

func sanitizeFreefallChatBody(body object, chosen object) {
	delete(body, "think")
	// OpenRouter sends reasoning: {"enabled": false} and usage: {"include": true}
	if reasoning := obj(body["reasoning"]); reasoning != nil {
		if enabled, ok := reasoning["enabled"].(bool); ok && !enabled {
			delete(body, "reasoning")
		} else if len(reasoning) == 1 && reasoning["enabled"] != nil {
			delete(body, "reasoning")
		}
	}
	if usage := obj(body["usage"]); usage != nil {
		if _, ok := usage["include"]; ok {
			delete(body, "usage")
		}
	}
	sanitizeFreefallReasoningEffort(body, chosen)
	normalizeAntigravityToolSchemas(body)
}

func sanitizeFreefallResponsesBody(body object, chosen object) {
	delete(body, "think")
	if reasoning := obj(body["reasoning"]); reasoning != nil {
		effort := strings.ToLower(strings.TrimSpace(str(reasoning["effort"])))
		if effort != "" {
			supported := efforts(chosen)
			if !contains(supported, effort) {
				if effort == "none" || len(supported) == 0 {
					delete(reasoning, "effort")
				} else {
					reasoning["effort"] = chooseValue("reasoning.effort", effort, supported)
				}
			}
		}
		if len(reasoning) == 0 {
			delete(body, "reasoning")
		}
	}
}

func normalizeFreefallPath(path string) string {
	switch path {
	case "/models", "/v1/models":
		return "/v1/models"
	case "/chat/completions", "/v1/chat/completions":
		return "/v1/chat/completions"
	case "/responses", "/v1/responses":
		return "/v1/responses"
	case "/responses/compact", "/v1/responses/compact":
		return "/v1/responses/compact"
	case "/messages", "/v1/messages":
		return "/v1/messages"
	case "/messages/count_tokens", "/v1/messages/count_tokens":
		return "/v1/messages/count_tokens"
	default:
		if strings.HasPrefix(path, "/v1/v1beta/") {
			return strings.TrimPrefix(path, "/v1")
		}
		return path
	}
}

func (a *App) freefall(w http.ResponseWriter, r *http.Request) {
	w, r, done := logProxyRequest(w, r, "Freefall")
	defer done()
	if r.Header.Get("Origin") != "" {
		respond(w, 403, object{"error": "Browser origins are not allowed"})
		return
	}

	path := normalizeFreefallPath(r.URL.Path)
	r.URL.Path = path

	if r.Method == http.MethodGet && path == "/healthz" {
		respond(w, http.StatusOK, object{"status": "ok"})
		return
	}

	state := a.snapshot()
	if !state.active() || !state.Freefall {
		switch {
		case strings.HasPrefix(path, "/v1/messages"):
			claudeError(w, http.StatusUnauthorized, "Freefall bridge not active")
		case isAntigravityGeminiPath(path):
			writeGeminiError(w, http.StatusUnauthorized, "Freefall bridge not active")
		default:
			respond(w, http.StatusUnauthorized, object{"error": "Freefall bridge not active"})
		}
		return
	}

	if r.Method == http.MethodGet && path == "/api/tags" {
		a.handleFreefallOllamaTags(w, r)
		return
	}

	if isAntigravityGeminiPath(path) {
		a.handleGeminiFor(w, r, freefallClient)
		return
	}

	if path == "/v1/messages" || path == "/v1/messages/count_tokens" {
		if r.Method != http.MethodPost {
			claudeError(w, http.StatusMethodNotAllowed, "POST required")
			return
		}
		a.routes.RLock()
		defer a.routes.RUnlock()
		a.handleAnthropicMessages(w, r, "Freefall", true)
		return
	}

	a.openAIFor(w, r, freefallClient)
}

func (a *App) handleFreefallOllamaTags(w http.ResponseWriter, r *http.Request) {
	models, err := a.freefallCatalog(r.Context())
	if err != nil {
		respond(w, http.StatusBadGateway, object{"error": err.Error()})
		return
	}
	out := make([]object, 0, len(models))
	for _, model := range models {
		id := str(model["id"])
		if id == "" {
			continue
		}
		out = append(out, object{"name": id, "model": id})
	}
	respond(w, http.StatusOK, object{"models": out})
}

func (a *App) prepareFreefallOpenAIRequest(w http.ResponseWriter, r *http.Request) (object, bool) {
	models, err := a.freefallCatalog(r.Context())
	if err != nil {
		respond(w, http.StatusBadGateway, object{"error": err.Error()})
		return nil, false
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		out := make([]object, 0, len(models))
		for _, model := range models {
			id := str(model["id"])
			if id == "" {
				continue
			}
			entry := clone(model)
			entry["object"] = "model"
			entry["created"] = number(model["created"])
			owner := str(model["vendor"])
			if owner == "" {
				owner = "copilot"
			}
			entry["owned_by"] = owner
			inputModalities := []string{"text"}
			if nested(model, "capabilities", "supports", "vision") == true {
				inputModalities = append(inputModalities, "image")
			}
			entry["architecture"] = object{"input_modalities": inputModalities}
			if nested(model, "capabilities", "supports", "tool_calls") == true {
				entry["supported_parameters"] = []string{"tools"}
			}
			out = append(out, entry)
		}
		respond(w, http.StatusOK, object{"object": "list", "data": out})
		return nil, false
	}

	body, err := readObject(r.Body, 256<<20)
	if err != nil {
		respond(w, http.StatusBadRequest, object{"error": "Invalid Freefall request: " + err.Error()})
		return nil, false
	}
	requested := str(body["model"])
	chosen, effort := resolveFreefallModel(models, requested)
	if chosen == nil {
		respond(w, http.StatusBadRequest, object{
			"error": object{
				"type":    "invalid_request_error",
				"code":    "model_not_found",
				"message": fmt.Sprintf("Model %q is unavailable for the selected Kobashi account; choose a current model", requested),
			},
		})
		return nil, false
	}
	body["model"] = chosen["id"]
	if r.URL.Path == "/v1/chat/completions" {
		if effort != "" {
			body["reasoning_effort"] = effort
			stripAntigravityThinkingBudget(body)
		}
		sanitizeFreefallChatBody(body, chosen)
		if !contains(stringsOf(chosen["supported_endpoints"]), "/chat/completions") {
			a.chatCompletionsViaResponses(w, r, body, requested)
			return nil, false
		}
	} else if r.URL.Path == "/v1/responses" || r.URL.Path == "/v1/responses/compact" {
		if effort != "" {
			reasoning := obj(body["reasoning"])
			if reasoning == nil {
				reasoning = object{}
				body["reasoning"] = reasoning
			}
			reasoning["effort"] = effort
		}
		sanitizeFreefallResponsesBody(body, chosen)
	}
	r.Body = io.NopCloser(bytes.NewReader(jsonBytesRaw(body)))
	return chosen, true
}

// anthropicViaResponses translates an Anthropic /v1/messages request targeting a
// Responses-only Copilot model by running it through chatCompletionsViaResponses
// and converting the OpenAI Chat Completions output back into Anthropic format.
func (a *App) anthropicViaResponses(w http.ResponseWriter, r *http.Request, anthropicBody, openAIReq object, responseModel string) {
	if responseModel == "" {
		responseModel = str(openAIReq["model"])
	}
	if anthropicBody["stream"] != true {
		rec := httptest.NewRecorder()
		a.chatCompletionsViaResponses(rec, r, openAIReq, responseModel)
		if rec.Code != http.StatusOK {
			claudeError(w, rec.Code, extractProxyErrorMessage(rec.Body.String()))
			return
		}
		var value object
		if json.Unmarshal(rec.Body.Bytes(), &value) != nil || value == nil {
			claudeError(w, http.StatusBadGateway, "Bad upstream JSON")
			return
		}
		respond(w, http.StatusOK, anthropicResponse(value, responseModel))
		return
	}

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
		a.chatCompletionsViaResponses(sw, r, openAIReq, responseModel)
		sw.finish()
	}()
	status := <-statusCh
	if status >= 400 {
		errMsg := <-errBodyCh
		_ = pr.Close()
		claudeError(w, status, extractProxyErrorMessage(errMsg))
		return
	}
	defer pr.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = translateStream(pr, w, responseModel, estimateTokens(anthropicBody))
}
