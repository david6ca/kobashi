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
	"os"
	"path/filepath"
	"runtime"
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

const (
	antigravityIDECloudCodeURLKey = "jetski.cloudCodeUrl"
	antigravityIDELSEnvKey        = "codeiumDev.languageServerEnv"
	antigravityIDEDisableOneLSKey = "codeiumDev.disableOneLS"
	antigravityLocalAPIKey        = "PROXY_MANAGED"
)

var antigravityEnvKeys = []string{
	"CLOUD_CODE_URL",
	"GOOGLE_GEMINI_BASE_URL",
	"AICODE_ENDPOINT_URL",
	"GEMINI_API_KEY",
}

type antigravityRestore struct {
	Files       []antigravityFileRestore `json:"files,omitempty"` // Legacy Enterprise Gateway records
	CLICreated  bool                     `json:"cliCreated,omitempty"`
	IDEPath     string                   `json:"idePath,omitempty"`
	IDECreated  bool                     `json:"ideCreated,omitempty"`
	EnvInjected bool                     `json:"envInjected,omitempty"`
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

func (a *App) antigravityCLISettingsPath() string {
	return filepath.Join(a.options.Home, ".gemini", "antigravity-cli", "settings.json")
}

func (a *App) antigravityIDESettingsPath() string {
	var dir string
	switch runtime.GOOS {
	case "windows":
		dir = filepath.Join(a.options.Home, "AppData", "Roaming", "Antigravity IDE")
	case "darwin":
		dir = filepath.Join(a.options.Home, "Library", "Application Support", "Antigravity IDE")
	default:
		dir = filepath.Join(a.options.Home, ".config", "Antigravity IDE")
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return ""
	}
	return filepath.Join(dir, "User", "settings.json")
}

func (a *App) antigravityCLICustomModelPrefix() string {
	return "gemini-api://" + a.AntigravityURL() + "/models/"
}

func (a *App) cleanupLegacyAntigravityGateway(saved *antigravityRestore) error {
	if saved != nil && len(saved.Files) > 0 {
		for _, record := range saved.Files {
			doc, err := a.readAntigravityConfig(record.Path)
			if err != nil || doc.data == nil {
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
		saved.Files = nil
		return nil
	}

	// Also clean up any Kobashi-managed Enterprise Gateway blocks left behind without a journal.
	for _, target := range a.antigravityTargets() {
		doc, err := a.readAntigravityConfig(target.path)
		if err != nil || doc.data == nil {
			continue
		}
		gw := obj(doc.root["gateway"])
		if gw == nil || str(gw["apiKey"]) != antigravityLocalAPIKey {
			continue
		}
		gwURL := str(gw["url"])
		if gwURL != a.AntigravityURL() && gwURL != a.AntigravityURL()+"/v1" {
			continue
		}
		nextRoot := clone(doc.root)
		delete(nextRoot, "gateway")
		delete(nextRoot, "models")
		if len(nextRoot) == 0 {
			if err = removeOptional(target.path); err != nil {
				return err
			}
		} else {
			doc.root = nextRoot
			if err = a.writeAntigravityConfig(doc); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *App) syncAntigravityCLISettings(models []object, saved *antigravityRestore) error {
	path := a.antigravityCLISettingsPath()
	doc, err := a.readAntigravityConfig(path)
	if err != nil {
		return err
	}
	if doc.data == nil && !saved.CLICreated {
		saved.CLICreated = true
	}

	nextRoot := clone(doc.root)
	cmc := obj(nextRoot["customModelsConfig"])
	if cmc == nil {
		cmc = object{}
	} else {
		cmc = clone(cmc)
	}

	prefix := a.antigravityCLICustomModelPrefix()
	kept := make([]any, 0)
	for _, item := range arr(cmc["customModels"]) {
		if m := obj(item); m != nil && strings.HasPrefix(str(m["modelName"]), prefix) {
			continue
		}
		kept = append(kept, item)
	}
	for _, choice := range antigravityModelChoices(models) {
		kept = append(kept, object{
			"modelName": prefix + choice.id,
			"label":     choice.name,
		})
	}
	cmc["customModels"] = kept
	nextRoot["customModelsConfig"] = cmc

	if bytes.Equal(jsonBytes(doc.root), jsonBytes(nextRoot)) {
		return nil
	}
	doc.root = nextRoot
	return a.writeAntigravityConfig(doc)
}

func (a *App) restoreAntigravityCLISettings(saved *antigravityRestore) error {
	path := a.antigravityCLISettingsPath()
	doc, err := a.readAntigravityConfig(path)
	if err != nil || doc.data == nil {
		return err
	}
	cmc := obj(doc.root["customModelsConfig"])
	if cmc == nil {
		return nil
	}

	prefix := a.antigravityCLICustomModelPrefix()
	nextRoot := clone(doc.root)
	nextCMC := clone(cmc)
	kept := make([]any, 0)
	changed := false
	for _, item := range arr(cmc["customModels"]) {
		if m := obj(item); m != nil && strings.HasPrefix(str(m["modelName"]), prefix) {
			changed = true
			continue
		}
		kept = append(kept, item)
	}
	if !changed {
		return nil
	}
	if len(kept) == 0 {
		delete(nextCMC, "customModels")
	} else {
		nextCMC["customModels"] = kept
	}
	if len(nextCMC) == 0 {
		delete(nextRoot, "customModelsConfig")
	} else {
		nextRoot["customModelsConfig"] = nextCMC
	}
	if saved.CLICreated && len(nextRoot) == 0 {
		return removeOptional(path)
	}
	doc.root = nextRoot
	return a.writeAntigravityConfig(doc)
}

func (a *App) syncAntigravityIDESettings(saved *antigravityRestore) error {
	path := a.antigravityIDESettingsPath()
	if path == "" {
		return nil
	}
	doc, err := a.readAntigravityConfig(path)
	if err != nil {
		return err
	}
	if saved.IDEPath == "" {
		saved.IDEPath = path
		saved.IDECreated = doc.data == nil
	}

	base := a.AntigravityURL()
	nextRoot := clone(doc.root)
	nextRoot[antigravityIDECloudCodeURLKey] = base
	nextRoot[antigravityIDEDisableOneLSKey] = true

	env := obj(nextRoot[antigravityIDELSEnvKey])
	if env == nil {
		env = object{}
	} else {
		env = clone(env)
	}
	if cur := str(env["GEMINI_API_KEY"]); cur == "" || cur == antigravityLocalAPIKey {
		env["GEMINI_API_KEY"] = antigravityLocalAPIKey
	}
	if cur := str(env["GOOGLE_GEMINI_BASE_URL"]); cur == "" || strings.HasPrefix(cur, "http://127.0.0.1:") || strings.HasPrefix(cur, "http://localhost:") {
		env["GOOGLE_GEMINI_BASE_URL"] = base
	}
	nextRoot[antigravityIDELSEnvKey] = env

	if bytes.Equal(jsonBytes(doc.root), jsonBytes(nextRoot)) {
		return nil
	}
	doc.root = nextRoot
	return a.writeAntigravityConfig(doc)
}

func (a *App) restoreAntigravityIDESettings(saved *antigravityRestore) error {
	path := saved.IDEPath
	if path == "" {
		path = a.antigravityIDESettingsPath()
	}
	if path == "" {
		return nil
	}
	doc, err := a.readAntigravityConfig(path)
	if err != nil || doc.data == nil {
		return err
	}

	base := a.AntigravityURL()
	nextRoot := clone(doc.root)
	changed := false
	if str(nextRoot[antigravityIDECloudCodeURLKey]) == base {
		delete(nextRoot, antigravityIDECloudCodeURLKey)
		changed = true
		if nextRoot[antigravityIDEDisableOneLSKey] == true {
			delete(nextRoot, antigravityIDEDisableOneLSKey)
		}
	}
	if env := obj(nextRoot[antigravityIDELSEnvKey]); env != nil {
		nextEnv := clone(env)
		envChanged := false
		if str(nextEnv["GEMINI_API_KEY"]) == antigravityLocalAPIKey {
			delete(nextEnv, "GEMINI_API_KEY")
			envChanged = true
		}
		if str(nextEnv["GOOGLE_GEMINI_BASE_URL"]) == base {
			delete(nextEnv, "GOOGLE_GEMINI_BASE_URL")
			envChanged = true
		}
		if envChanged {
			changed = true
			if len(nextEnv) == 0 {
				delete(nextRoot, antigravityIDELSEnvKey)
			} else {
				nextRoot[antigravityIDELSEnvKey] = nextEnv
			}
		}
	}
	if !changed {
		return nil
	}
	if saved.IDECreated && len(nextRoot) == 0 {
		return removeOptional(path)
	}
	doc.root = nextRoot
	return a.writeAntigravityConfig(doc)
}

func (a *App) syncAntigravityEnvironment(saved *antigravityRestore) error {
	base := a.AntigravityURL()
	desired := map[string]string{
		"CLOUD_CODE_URL":         base,
		"GOOGLE_GEMINI_BASE_URL": base,
		"AICODE_ENDPOINT_URL":    base,
	}
	existingKey, err := a.readEnvironment("GEMINI_API_KEY")
	if err != nil {
		return err
	}
	if existingKey == nil || *existingKey == "" || *existingKey == antigravityLocalAPIKey {
		desired["GEMINI_API_KEY"] = antigravityLocalAPIKey
	}

	toWrite := map[string]string{}
	for key, val := range desired {
		current, err := a.readEnvironment(key)
		if err != nil {
			return err
		}
		if current == nil || *current != val {
			toWrite[key] = val
		}
	}
	if len(toWrite) > 0 {
		if err := a.injectEnvironment(toWrite); err != nil {
			return err
		}
	}
	saved.EnvInjected = true
	return nil
}

func (a *App) injectAntigravity() error {
	if err := acquireClientAccess(a.options.Home, "antigravity"); err != nil {
		return err
	}
	models, err := a.antigravityCatalog(a.ctx)
	if err != nil {
		return err
	}
	saved, err := a.antigravityJournal()
	if err != nil {
		return err
	}
	if saved == nil {
		saved = &antigravityRestore{}
	}
	previousJournal := jsonBytes(saved)

	// Clean up any legacy Enterprise Gateway entries so Google OAuth and Remote Control stay active.
	if err := a.cleanupLegacyAntigravityGateway(saved); err != nil {
		return err
	}
	if err := a.syncAntigravityEnvironment(saved); err != nil {
		return err
	}
	if err := a.syncAntigravityCLISettings(models, saved); err != nil {
		return err
	}
	if err := a.syncAntigravityIDESettings(saved); err != nil {
		return err
	}
	if !bytes.Equal(previousJournal, jsonBytes(saved)) {
		if err := writeJSON(a.path("antigravity-restore.json"), saved); err != nil {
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
	if err = a.cleanupLegacyAntigravityGateway(saved); err != nil {
		return err
	}
	if err = a.restoreAntigravityCLISettings(saved); err != nil {
		return err
	}
	if err = a.restoreAntigravityIDESettings(saved); err != nil {
		return err
	}
	if err = a.restoreEnvironment(antigravityEnvKeys); err != nil {
		return err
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

	path := r.URL.Path
	if r.Method == http.MethodGet && path == "/healthz" {
		respond(w, http.StatusOK, object{"status": "ok"})
		return
	}

	// CloudCode OAuth passthrough + BYOM model catalog / orchestrator injection.
	if strings.HasPrefix(path, "/v1internal:") || strings.HasPrefix(path, "/v1internal/") {
		a.handleAntigravityCloudCode(w, r)
		return
	}

	// AICode OAuth passthrough (Desktop App 2.0 Remote Control, config, experiments).
	if strings.HasPrefix(path, "/v1alpha:") || strings.HasPrefix(path, "/v1alpha/") ||
		strings.HasPrefix(path, "/v1main:") || strings.HasPrefix(path, "/v1main/") {
		a.handleAntigravityAICode(w, r)
		return
	}

	// Telemetry / batchCreateLogs: acknowledge legacy Enterprise Gateway bearer, otherwise passthrough to AICode.
	if r.Method == http.MethodPost && (strings.HasPrefix(path, "/v1beta:") || strings.HasPrefix(path, "/v1/v1beta:")) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer PROXY_MANAGED")) == 1 {
			respond(w, http.StatusOK, object{})
			return
		}
		a.handleAntigravityAICode(w, r)
		return
	}

	// Gemini wire API for BYOM models (Desktop App 2.0, IDE, CLI).
	if isAntigravityGeminiPath(path) {
		a.handleAntigravityGemini(w, r)
		return
	}

	// Legacy OpenAI-compatible endpoints.
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer PROXY_MANAGED")) != 1 {
		respond(w, 401, object{"error": "Set the Google Antigravity gateway API key to PROXY_MANAGED"})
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
			list = append(list, object{"id": choice.id, "name": choice.name, "object": "model", "owned_by": "kobashi"})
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
		respond(w, 400, object{"error": "This Google Antigravity model is unavailable for the selected Kobashi account; choose a current model"})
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
	r.Body = io.NopCloser(bytes.NewReader(jsonBytesRaw(body)))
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
