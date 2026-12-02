package bridge

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const antigravityMaxModels = 32

type antigravityModelChoice struct {
	id     string
	name   string
	model  object
	effort string
}

var antigravityThinkingLabels = map[string]string{
	"low":    "Low",
	"medium": "Medium",
	"high":   "High",
	"xhigh":  "XHigh",
	"max":    "Max",
}

var antigravityEffortPriority = []string{"medium", "high", "low", "xhigh", "max"}

var antigravityFeaturedOrder = []string{"gemini", "grok", "astra", "sol", "terra", "luna"}

func antigravityOrderModels(models []object) []object {
	if len(models) <= 1 {
		return models
	}
	used := make([]bool, len(models))
	ordered := make([]object, 0, len(models))
	for _, token := range antigravityFeaturedOrder {
		for i, model := range models {
			if used[i] {
				continue
			}
			if strings.Contains(strings.ToLower(str(model["id"])), token) {
				used[i] = true
				ordered = append(ordered, model)
				break
			}
		}
	}
	for i, model := range models {
		if !used[i] {
			ordered = append(ordered, model)
		}
	}
	return ordered
}

func antigravitySupportedEfforts(model object) []string {
	var out []string
	for _, effort := range efforts(model) {
		if _, ok := antigravityThinkingLabels[effort]; ok {
			out = append(out, effort)
		}
	}
	return out
}

func antigravitySelectEfforts(supported []string, limit int) []string {
	if len(supported) <= limit {
		return supported
	}
	chosen := map[string]bool{}
	for _, effort := range antigravityEffortPriority {
		if len(chosen) >= limit {
			break
		}
		if contains(supported, effort) {
			chosen[effort] = true
		}
	}
	out := make([]string, 0, limit)
	for _, effort := range supported {
		if chosen[effort] {
			out = append(out, effort)
		}
	}
	return out
}

func antigravityModelChoices(models []object) []antigravityModelChoice {
	if len(models) == 0 {
		return []antigravityModelChoice{}
	}
	// Antigravity enforces a hard 32-entry placeholder limit on models.list.
	// Order featured latest models first, reserve 1 slot per model, and spend
	// remaining slots expanding thinking levels for top models.
	ordered := antigravityOrderModels(models)
	if len(ordered) > antigravityMaxModels {
		ordered = ordered[:antigravityMaxModels]
	}
	extraBudget := antigravityMaxModels - len(ordered)
	choices := make([]antigravityModelChoice, 0, antigravityMaxModels)
	for _, model := range ordered {
		id, name := str(model["id"]), str(model["name"])
		if name == "" {
			name = id
		}
		supported := antigravitySupportedEfforts(model)
		slots := 1
		if len(supported) > 1 && extraBudget > 0 {
			add := min(len(supported)-1, extraBudget)
			slots += add
			extraBudget -= add
		}
		if slots >= 2 {
			for _, effort := range antigravitySelectEfforts(supported, slots) {
				choices = append(choices, antigravityModelChoice{
					id:     id + "@" + effort,
					name:   name + " (" + antigravityThinkingLabels[effort] + ")",
					model:  model,
					effort: effort,
				})
			}
			continue
		}
		choices = append(choices, antigravityModelChoice{id: id, name: name, model: model})
	}
	return choices
}

type antigravityFileRestore struct {
	Path            string `json:"path"`
	Created         bool   `json:"created"`
	HadGateway      bool   `json:"hadGateway,omitempty"`
	OriginalGateway any    `json:"originalGateway,omitempty"`
	ManagedGateway  object `json:"managedGateway,omitempty"`
	PreviousGateway object `json:"previousGateway,omitempty"`
	HadModels       bool   `json:"hadModels,omitempty"`
	OriginalModels  any    `json:"originalModels,omitempty"`
	ManagedModels   object `json:"managedModels,omitempty"`
	PreviousModels  object `json:"previousModels,omitempty"`
}

type antigravityRestore struct {
	Files []antigravityFileRestore `json:"files,omitempty"`
}

type antigravityTarget struct {
	path string
	url  string
}

type antigravityDocument struct {
	path string
	root object
	data []byte
}

func (a *App) antigravityTargets() []antigravityTarget {
	return []antigravityTarget{
		{
			path: filepath.Join(a.options.Home, ".antigravity", "settings.json"),
			url:  a.AntigravityURL(),
		},
		{
			path: filepath.Join(a.options.Home, ".gemini", "config", "config.json"),
			url:  a.AntigravityURL() + "/v1",
		},
	}
}

func (a *App) readAntigravityConfig(path string) (antigravityDocument, error) {
	doc := antigravityDocument{path: path, root: object{}}
	data, err := readOptional(path)
	if err != nil || data == nil {
		return doc, err
	}
	doc.data = data
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF {
		return doc, fmt.Errorf("Invalid Google Antigravity config at %s; existing configuration was preserved", filepath.Base(path))
	}
	root, ok := value.(map[string]any)
	if !ok {
		return doc, fmt.Errorf("Google Antigravity config at %s must be a JSON object", filepath.Base(path))
	}
	doc.root = root
	return doc, nil
}

func (a *App) writeAntigravityConfig(doc antigravityDocument) error {
	current, err := readOptional(doc.path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, doc.data) {
		return errors.New("Google Antigravity configuration changed; try again")
	}
	return writeJSON(doc.path, doc.root)
}

func (a *App) antigravityCatalog(ctx context.Context) ([]object, error) {
	raw, err := a.discover(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("Google Antigravity model discovery: %w", err)
	}
	seen := map[string]bool{}
	models := []object{}
	for _, model := range raw {
		id := str(model["id"])
		policy, kind := str(nested(model, "policy", "state")), str(nested(model, "capabilities", "type"))
		endpoints := stringsOf(model["supported_endpoints"])
		if id == "" || seen[id] || internalModelPattern.MatchString(id+" "+str(model["name"])+" "+str(model["description"])) ||
			(policy != "" && policy != "enabled") || (kind != "" && kind != "chat") || model["model_picker_enabled"] == false ||
			nested(model, "capabilities", "supports", "tool_calls") == false || nested(model, "capabilities", "supports", "streaming") == false ||
			(!contains(endpoints, "/chat/completions") && !contains(endpoints, "/responses")) {
			continue
		}
		seen[id] = true
		models = append(models, model)
	}
	sort.SliceStable(models, func(i, j int) bool { return modelLess(str(models[i]["id"]), str(models[j]["id"])) })
	if len(models) == 0 {
		return nil, errors.New("This account has no compatible Google Antigravity models")
	}
	models = antigravityOrderModels(models)
	if len(models) > antigravityMaxModels {
		models = models[:antigravityMaxModels]
	}
	return models, nil
}

func (a *App) antigravityModelsConfig(models []object) object {
	choices := antigravityModelChoices(models)
	list := make([]any, 0, len(choices))
	defaultID := ""
	firstModelID := ""
	if len(choices) > 0 {
		firstModelID = str(choices[0].model["id"])
	}
	for _, choice := range choices {
		model := choice.model
		if defaultID == "" {
			defaultID = choice.id
		}
		if firstModelID != "" && str(model["id"]) == firstModelID && choice.effort == "medium" {
			defaultID = choice.id
		}
		supports := obj(nested(model, "capabilities", "supports"))
		entry := object{
			"modelId":          choice.id,
			"displayName":      choice.name,
			"supportsImages":   supports["vision"] == true,
			"supportsThinking": choice.effort != "" || len(efforts(model)) > 0,
		}
		maxTokens := number(nested(model, "capabilities", "limits", "max_context_window_tokens"))
		if maxTokens <= 0 {
			maxTokens = number(nested(model, "capabilities", "limits", "max_prompt_tokens"))
		}
		maxOutput := number(nested(model, "capabilities", "limits", "max_output_tokens"))
		if maxTokens > 0 {
			entry["maxTokens"] = maxTokens
		}
		if maxOutput > 0 {
			if maxTokens > 0 && maxOutput >= maxTokens {
				// Antigravity rejects requests when maxOutputTokens >= maxTokens.
				maxOutput = maxTokens / 2
			}
			if maxOutput > 0 {
				entry["maxOutputTokens"] = maxOutput
			}
		}
		list = append(list, entry)
	}
	return object{
		"defaultModelId": defaultID,
		"list":           list,
	}
}

func antigravityGatewayConfig(gatewayURL string) object {
	return object{
		"enabled":      true,
		"url":          gatewayURL,
		"apiKey":       "PROXY_MANAGED",
		"wireProtocol": "openai",
	}
}

func antigravityMatches(current any, managed, previous object) bool {
	if managed != nil && bytes.Equal(jsonBytes(current), jsonBytes(managed)) {
		return true
	}
	if previous != nil && bytes.Equal(jsonBytes(current), jsonBytes(previous)) {
		return true
	}
	return false
}

func (a *App) antigravityJournal() (*antigravityRestore, error) {
	data, err := readOptional(a.path("antigravity-restore.json"))
	if err != nil || data == nil {
		return nil, err
	}
	var saved antigravityRestore
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&saved) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("Invalid saved Google Antigravity configuration")
	}
	return &saved, nil
}

func (a *App) injectAntigravity() error {
	if err := acquireClientAccess(a.options.Home, "antigravity"); err != nil {
		return err
	}
	models, err := a.antigravityCatalog(a.ctx)
	if err != nil {
		return err
	}
	return a.syncAntigravityConfig(a.antigravityModelsConfig(models))
}

func (a *App) syncAntigravityConfig(modelsConfig object) error {
	saved, err := a.antigravityJournal()
	if err != nil {
		return err
	}
	if saved == nil {
		saved = &antigravityRestore{}
	}
	previousJournal := jsonBytes(saved)
	byPath := map[string]antigravityFileRestore{}
	for _, record := range saved.Files {
		byPath[record.Path] = record
	}

	targets := a.antigravityTargets()
	docs := make([]antigravityDocument, 0, len(targets))
	changedFlags := make([]bool, 0, len(targets))
	for _, target := range targets {
		doc, err := a.readAntigravityConfig(target.path)
		if err != nil {
			return err
		}
		record, existed := byPath[target.path]
		if !existed {
			record = antigravityFileRestore{Path: target.path, Created: doc.data == nil}
			if val, ok := doc.root["gateway"]; ok {
				record.HadGateway = true
				record.OriginalGateway = val
			}
			if val, ok := doc.root["models"]; ok {
				record.HadModels = true
				record.OriginalModels = val
			}
		}

		desiredGateway := antigravityGatewayConfig(target.url)
		nextRoot := clone(doc.root)

		currentGateway, hasGateway := doc.root["gateway"]
		if !existed || !hasGateway || antigravityMatches(currentGateway, record.ManagedGateway, record.PreviousGateway) {
			if !bytes.Equal(jsonBytes(record.ManagedGateway), jsonBytes(desiredGateway)) {
				record.PreviousGateway = record.ManagedGateway
				record.ManagedGateway = desiredGateway
			}
			nextRoot["gateway"] = desiredGateway
		}

		currentModels, hasModels := doc.root["models"]
		if !existed || !hasModels || antigravityMatches(currentModels, record.ManagedModels, record.PreviousModels) {
			if !bytes.Equal(jsonBytes(record.ManagedModels), jsonBytes(modelsConfig)) {
				record.PreviousModels = record.ManagedModels
				record.ManagedModels = modelsConfig
			}
			nextRoot["models"] = modelsConfig
		}

		byPath[target.path] = record
		changed := !bytes.Equal(jsonBytes(doc.root), jsonBytes(nextRoot))
		doc.root = nextRoot
		docs = append(docs, doc)
		changedFlags = append(changedFlags, changed)
	}

	saved.Files = make([]antigravityFileRestore, 0, len(byPath))
	paths := make([]string, 0, len(byPath))
	for p := range byPath {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		saved.Files = append(saved.Files, byPath[p])
	}

	if !bytes.Equal(previousJournal, jsonBytes(saved)) {
		if err = writeJSON(a.path("antigravity-restore.json"), saved); err != nil {
			return err
		}
	}
	for i, doc := range docs {
		if !changedFlags[i] {
			continue
		}
		if err = a.writeAntigravityConfig(doc); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) restoreAntigravity() error {
	saved, err := a.antigravityJournal()
	if err != nil || saved == nil {
		return err
	}
	if err = acquireClientAccess(a.options.Home, "antigravity"); err != nil {
		return err
	}
	for _, record := range saved.Files {
		doc, err := a.readAntigravityConfig(record.Path)
		if err != nil {
			return err
		}
		if doc.data == nil {
			continue
		}
		nextRoot := clone(doc.root)
		changed := false
		if currentGateway, ok := doc.root["gateway"]; ok && antigravityMatches(currentGateway, record.ManagedGateway, record.PreviousGateway) {
			changed = true
			if record.HadGateway {
				nextRoot["gateway"] = record.OriginalGateway
			} else {
				delete(nextRoot, "gateway")
			}
		}
		if currentModels, ok := doc.root["models"]; ok && antigravityMatches(currentModels, record.ManagedModels, record.PreviousModels) {
			changed = true
			if record.HadModels {
				nextRoot["models"] = record.OriginalModels
			} else {
				delete(nextRoot, "models")
			}
		}
		if changed {
			if record.Created && len(nextRoot) == 0 {
				if err = removeOptional(record.Path); err != nil {
					return err
				}
			} else {
				doc.root = nextRoot
				if err = a.writeAntigravityConfig(doc); err != nil {
					return err
				}
			}
		}
	}
	return removeOptional(a.path("antigravity-restore.json"))
}

func (a *App) toggleAntigravity() error {
	if !a.routes.TryLock() {
		return errors.New("A request is running. Try again when it finishes")
	}
	defer a.routes.Unlock()
	previous := a.snapshot()
	if !previous.active() {
		return errors.New("not connected")
	}
	next := previous
	next.Antigravity = !previous.Antigravity
	if next.Antigravity {
		if err := a.injectAntigravity(); err != nil {
			return errors.Join(err, a.restoreAntigravity())
		}
	} else if err := a.restoreAntigravity(); err != nil {
		return err
	}
	if err := writeJSON(a.path("session.json"), next); err != nil {
		if next.Antigravity {
			return errors.Join(err, a.restoreAntigravity())
		}
		return errors.Join(err, a.injectAntigravity())
	}
	a.mu.Lock()
	a.state = next
	a.mu.Unlock()
	return nil
}

func (a *App) startAntigravityWatcher() {
	a.antigravityWatchOnce.Do(func() {
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			lastError := ""
			for {
				select {
				case <-a.ctx.Done():
					return
				case <-ticker.C:
					if !a.actions.TryLock() {
						continue
					}
					if a.ctx.Err() != nil {
						a.actions.Unlock()
						return
					}
					state := a.snapshot()
					if !state.active() || !state.Antigravity {
						a.actions.Unlock()
						continue
					}
					err := a.injectAntigravity()
					a.actions.Unlock()
					if err != nil && a.ctx.Err() == nil {
						if err.Error() != lastError {
							a.report(err)
						}
						lastError = err.Error()
					} else {
						lastError = ""
					}
				}
			}
		}()
	})
}

func normalizeAntigravityPath(path string) string {
	switch path {
	case "/models", "/v1/models", "/v1/v1/models":
		return "/v1/models"
	case "/chat/completions", "/v1/chat/completions", "/v1/v1/chat/completions":
		return "/v1/chat/completions"
	default:
		return path
	}
}

func (a *App) antigravity(w http.ResponseWriter, r *http.Request) {
	w, r, done := logProxyRequest(w, r, "Antigravity")
	defer done()
	if r.Header.Get("Origin") != "" {
		respond(w, 403, object{"error": "Browser origins are not allowed"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer PROXY_MANAGED")) != 1 {
		respond(w, 401, object{"error": "Set the Google Antigravity gateway API key to PROXY_MANAGED"})
		return
	}
	// Acknowledge Antigravity background telemetry endpoints as required by the gateway spec.
	if r.Method == "POST" && (strings.HasPrefix(r.URL.Path, "/v1beta:") || strings.HasPrefix(r.URL.Path, "/v1/v1beta:")) {
		respond(w, 200, object{})
		return
	}
	r.URL.Path = normalizeAntigravityPath(r.URL.Path)
	if !((r.Method == "GET" && r.URL.Path == "/v1/models") || (r.Method == "POST" && r.URL.Path == "/v1/chat/completions")) {
		respond(w, 404, object{"error": "Inference endpoint not found"})
		return
	}
	a.openAIFor(w, r, antigravityClient)
}

func (a *App) prepareAntigravityRequest(w http.ResponseWriter, r *http.Request, s session) bool {
	models, err := a.antigravityCatalog(r.Context())
	if err != nil {
		respond(w, 502, object{"error": err.Error()})
		return false
	}
	if r.Method == "GET" {
		list := []any{}
		for _, choice := range antigravityModelChoices(models) {
			list = append(list, object{"id": choice.id, "name": choice.name, "object": "model", "owned_by": "modelbridge"})
		}
		respond(w, 200, object{"object": "list", "data": list})
		return false
	}
	body, err := readObject(r.Body, 256<<20)
	if err != nil {
		respond(w, 400, object{"error": "Invalid Google Antigravity request"})
		return false
	}
	requested := str(body["model"])
	chosen, effort := resolveAntigravityModel(models, requested)
	if chosen == nil {
		respond(w, 400, object{"error": "This Google Antigravity model is unavailable for the selected ModelBridge account; choose a current model"})
		return false
	}
	body["model"] = chosen["id"]
	if effort != "" {
		body["reasoning_effort"] = effort
		stripAntigravityThinkingBudget(body)
	}
	normalizeAntigravityToolSchemas(body)
	if s.LocalModel == "" && !contains(stringsOf(chosen["supported_endpoints"]), "/chat/completions") {
		a.workBuddyResponses(w, r, body, requested)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(jsonBytes(body)))
	return true
}

func resolveAntigravityModel(models []object, requested string) (object, string) {
	lookup := strings.TrimPrefix(requested, workBuddyModelPrefix)
	for _, model := range models {
		if str(model["id"]) == lookup {
			return model, ""
		}
	}
	normalized := strings.ReplaceAll(lookup, "%40", "@")
	if idx := strings.LastIndexByte(normalized, '@'); idx > 0 {
		base, level := normalized[:idx], normalized[idx+1:]
		for _, model := range models {
			if str(model["id"]) == base && contains(efforts(model), level) {
				return model, level
			}
		}
	}
	if rest, ok := strings.CutPrefix(requested, workBuddyModelPrefix); ok {
		if base, level, ok := strings.Cut(rest, "/reasoning/"); ok {
			for _, model := range models {
				if str(model["id"]) == base && contains(efforts(model), level) {
					return model, level
				}
			}
		}
	}
	return nil, ""
}

func stripAntigravityThinkingBudget(body object) {
	if tc := obj(nested(body, "generationConfig", "thinkingConfig")); tc != nil {
		delete(tc, "thinkingBudget")
	}
	if thinking := obj(body["thinking"]); thinking != nil {
		delete(thinking, "budget_tokens")
	}
}

func normalizeAntigravityToolSchemas(body object) {
	gemini := isGeminiModel(str(body["model"]))
	for _, item := range arr(body["tools"]) {
		tool := obj(item)
		if tool == nil {
			continue
		}
		fn := obj(tool["function"])
		if fn == nil {
			continue
		}
		params := obj(fn["parameters"])
		if params == nil {
			continue
		}
		if str(params["type"]) == "" {
			params["type"] = "object"
		}
		normalizeAntigravitySchema(params, true)
		if gemini {
			dropNonStringEnums(params)
		}
	}
}

func normalizeAntigravitySchema(schema object, topLevel bool) {
	if schema == nil {
		return
	}
	if kind := str(schema["type"]); kind != "" {
		if lower := strings.ToLower(kind); lower != kind {
			schema["type"] = lower
		}
	}
	switch str(schema["type"]) {
	case "object":
		props := obj(schema["properties"])
		if props == nil {
			if _, hasProps := schema["properties"]; topLevel || hasProps {
				props = object{}
				schema["properties"] = props
			}
		}
		for _, value := range props {
			normalizeAntigravitySchema(obj(value), false)
		}
	case "array":
		if items := obj(schema["items"]); items != nil {
			normalizeAntigravitySchema(items, false)
		} else if schema["items"] == nil {
			schema["items"] = object{}
		}
	}
	if additional := obj(schema["additionalProperties"]); additional != nil {
		normalizeAntigravitySchema(additional, false)
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		for _, branch := range arr(schema[key]) {
			normalizeAntigravitySchema(obj(branch), false)
		}
	}
	for _, key := range []string{"$defs", "definitions"} {
		for _, def := range obj(schema[key]) {
			normalizeAntigravitySchema(obj(def), false)
		}
	}
}
