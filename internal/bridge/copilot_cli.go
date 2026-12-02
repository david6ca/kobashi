package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const copilotCLIProviderName = "kobashi"

var copilotCLIAllowedProviderKeys = map[string]bool{
	"name":                   true,
	"type":                   true,
	"wireApi":                true,
	"transport":              true,
	"baseUrl":                true,
	"apiKey":                 true,
	"bearerToken":            true,
	"azure":                  true,
	"headers":                true,
	"modelProvider":          true,
	"hasBearerTokenProvider": true,
}

var copilotCLIAllowedModelKeys = map[string]bool{
	"id":                     true,
	"provider":               true,
	"wireModel":              true,
	"modelId":                true,
	"name":                   true,
	"maxPromptTokens":        true,
	"maxContextWindowTokens": true,
	"maxOutputTokens":        true,
	"capabilities":           true,
	"systemMessage":          true,
	"metadata":               true,
}

func (a *App) copilotCLIProvidersPath() string {
	return filepath.Join(a.options.Home, ".copilot", "providers.json")
}

func (a *App) readCopilotCLIProviders() (object, bool, error) {
	path := a.copilotCLIProvidersPath()
	data, err := readOptional(path)
	if err != nil {
		return nil, false, err
	}
	if data == nil {
		return object{"providers": []any{}, "models": []any{}}, false, nil
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return object{"providers": []any{}, "models": []any{}}, true, nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, true, fmt.Errorf("invalid Copilot CLI providers.json at %s; existing file was preserved", path)
	}
	root, ok := value.(map[string]any)
	if !ok {
		return nil, true, fmt.Errorf("Copilot CLI providers.json at %s must be a JSON object", path)
	}
	return root, true, nil
}

func (a *App) syncCopilotCLIProvidersCached() error {
	a.mu.Lock()
	raw := a.rawModels
	a.mu.Unlock()
	if len(raw) == 0 {
		return nil
	}
	return a.syncCopilotCLIProvidersWithModels(raw)
}

func (a *App) syncCopilotCLIProvidersWithModels(raw []object) error {
	models := []object{}
	wireAPI := "completions"
	for _, model := range raw {
		id := str(model["id"])
		policy, kind := str(nested(model, "policy", "state")), str(nested(model, "capabilities", "type"))
		endpoints := stringsOf(model["supported_endpoints"])
		if id == "" || internalModelPattern.MatchString(id+" "+str(model["name"])+" "+str(model["description"])) ||
			(policy != "" && policy != "enabled") || (kind != "" && kind != "chat") || model["model_picker_enabled"] == false {
			continue
		}
		if contains(endpoints, "/chat/completions") {
			models = append(models, model)
		}
	}
	if len(models) == 0 {
		wireAPI = "responses"
		for _, model := range raw {
			id := str(model["id"])
			policy, kind := str(nested(model, "policy", "state")), str(nested(model, "capabilities", "type"))
			endpoints := stringsOf(model["supported_endpoints"])
			if id == "" || internalModelPattern.MatchString(id+" "+str(model["name"])+" "+str(model["description"])) ||
				(policy != "" && policy != "enabled") || (kind != "" && kind != "chat") || model["model_picker_enabled"] == false {
				continue
			}
			if contains(endpoints, "/responses") {
				models = append(models, model)
			}
		}
	}
	if len(models) == 0 {
		return nil
	}
	doc, _, err := a.readCopilotCLIProviders()
	if err != nil {
		return err
	}
	providers := []any{}
	for _, item := range arr(doc["providers"]) {
		name := str(obj(item)["name"])
		if name == copilotCLIProviderName || name == "modelbridge" {
			continue
		}
		providers = append(providers, item)
	}
	providers = append(providers, object{
		"name":    copilotCLIProviderName,
		"type":    "openai",
		"wireApi": wireAPI,
		"baseUrl": a.CopilotURL(),
		"apiKey":  "PROXY_MANAGED",
	})
	doc["providers"] = providers

	modelEntries := []any{}
	for _, item := range arr(doc["models"]) {
		provider := str(obj(item)["provider"])
		if provider == copilotCLIProviderName || provider == "modelbridge" {
			continue
		}
		modelEntries = append(modelEntries, item)
	}
	seenIDs := map[string]bool{}
	for _, model := range models {
		id := str(model["id"])
		if id == "" || seenIDs[id] {
			continue
		}
		seenIDs[id] = true
		entry := object{
			"id":       id,
			"provider": copilotCLIProviderName,
		}
		if name := str(model["name"]); name != "" {
			entry["name"] = name
		}
		maxContext := number(nested(model, "capabilities", "limits", "max_context_window_tokens"))
		maxPrompt := number(nested(model, "capabilities", "limits", "max_prompt_tokens"))
		maxOutput := number(nested(model, "capabilities", "limits", "max_output_tokens"))
		if maxContext > 0 {
			entry["maxContextWindowTokens"] = maxContext
		}
		if maxOutput > 0 {
			entry["maxOutputTokens"] = maxOutput
		}
		if maxPrompt <= 0 && maxContext > 0 && maxOutput > 0 && maxContext > maxOutput {
			maxPrompt = maxContext - maxOutput
		}
		if maxPrompt > 0 {
			entry["maxPromptTokens"] = maxPrompt
		}
		modelEntries = append(modelEntries, entry)
	}
	doc["models"] = modelEntries
	if err := validateCopilotCLIProvidersDocument(doc, copilotCLIProviderName); err != nil {
		return err
	}
	return writeJSON(a.copilotCLIProvidersPath(), doc)
}

func (a *App) removeCopilotCLIProviders() error {
	doc, exists, err := a.readCopilotCLIProviders()
	if err != nil || !exists {
		return err
	}
	providers := []any{}
	changed := false
	for _, item := range arr(doc["providers"]) {
		name := str(obj(item)["name"])
		if name == copilotCLIProviderName || name == "modelbridge" {
			changed = true
			continue
		}
		providers = append(providers, item)
	}
	models := []any{}
	for _, item := range arr(doc["models"]) {
		provider := str(obj(item)["provider"])
		if provider == copilotCLIProviderName || provider == "modelbridge" {
			changed = true
			continue
		}
		models = append(models, item)
	}
	if !changed {
		return nil
	}
	if len(providers) == 0 && len(models) == 0 && len(doc) <= 2 {
		if err := os.Remove(a.copilotCLIProvidersPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	doc["providers"] = providers
	doc["models"] = models
	if err := validateCopilotCLIProvidersDocument(doc, ""); err != nil {
		return err
	}
	return writeJSON(a.copilotCLIProvidersPath(), doc)
}

func validateCopilotCLIProvidersDocument(doc object, ownProvider string) error {
	if doc == nil {
		return errors.New("Copilot CLI providers.json must be a JSON object")
	}
	providersRaw, ok := doc["providers"]
	if !ok {
		return errors.New("Copilot CLI providers.json is missing providers")
	}
	providers := arr(providersRaw)
	if providers == nil {
		return errors.New("Copilot CLI providers.json providers must be an array")
	}
	providerNames := map[string]bool{}
	for i, raw := range providers {
		p := obj(raw)
		if p == nil {
			return fmt.Errorf("providers[%d] must be an object", i)
		}
		name := str(p["name"])
		if err := validateCopilotCLIProviderName(name); err != nil {
			return fmt.Errorf("providers[%d].name: %w", i, err)
		}
		if providerNames[name] {
			return fmt.Errorf("duplicate provider name %q in Copilot CLI providers.json", name)
		}
		providerNames[name] = true
		if ownProvider != "" && name == ownProvider {
			for k := range p {
				if !copilotCLIAllowedProviderKeys[k] {
					return fmt.Errorf("providers[%d] has unsupported key %q", i, k)
				}
			}
			if hasControlChars(p) {
				return fmt.Errorf("providers[%d] contains control characters", i)
			}
		}
		if pType := str(p["type"]); pType != "" && !contains([]string{"openai", "azure", "anthropic"}, pType) {
			return fmt.Errorf("providers[%d].type %q is invalid", i, pType)
		}
		wireAPI := str(p["wireApi"])
		if wireAPI != "" && !contains([]string{"completions", "responses"}, wireAPI) {
			return fmt.Errorf("providers[%d].wireApi %q is invalid", i, wireAPI)
		}
		transport := str(p["transport"])
		if transport != "" && !contains([]string{"http", "websockets"}, transport) {
			return fmt.Errorf("providers[%d].transport %q is invalid", i, transport)
		}
		if transport == "websockets" && wireAPI != "responses" {
			return fmt.Errorf("providers[%d] websockets transport requires wireApi=responses", i)
		}
		if base := str(p["baseUrl"]); base != "" {
			parsed, err := url.Parse(base)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
				return fmt.Errorf("providers[%d].baseUrl %q is not a valid http(s) URL", i, base)
			}
		}
	}
	if modelsRaw, ok := doc["models"]; ok && modelsRaw != nil {
		models := arr(modelsRaw)
		if models == nil {
			return errors.New("Copilot CLI providers.json models must be an array")
		}
		seen := map[string]bool{}
		for i, raw := range models {
			m := obj(raw)
			if m == nil {
				return fmt.Errorf("models[%d] must be an object", i)
			}
			id := str(m["id"])
			provider := str(m["provider"])
			if id == "" {
				return fmt.Errorf("models[%d].id is required", i)
			}
			if !providerNames[provider] {
				return fmt.Errorf("models[%d].provider %q does not match any provider", i, provider)
			}
			key := provider + "\x00" + id
			if seen[key] {
				return fmt.Errorf("duplicate model %q for provider %q", id, provider)
			}
			seen[key] = true
			if ownProvider != "" && provider == ownProvider {
				for k := range m {
					if !copilotCLIAllowedModelKeys[k] {
						return fmt.Errorf("models[%d] has unsupported key %q", i, k)
					}
				}
				if hasControlChars(m) {
					return fmt.Errorf("models[%d] contains control characters", i)
				}
			}
			for _, limitKey := range []string{"maxPromptTokens", "maxContextWindowTokens", "maxOutputTokens"} {
				if val, exists := m[limitKey]; exists && val != nil {
					if !validCopilotTokenLimit(val) {
						return fmt.Errorf("models[%d].%s must be an integer in 0..%d", i, limitKey, math.MaxUint32)
					}
				}
			}
		}
	}
	return nil
}

func validateCopilotCLIProviderName(name string) error {
	if name == "" || len([]rune(name)) > 64 || strings.ContainsRune(name, '/') {
		return fmt.Errorf("invalid provider name %q", name)
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("invalid provider name %q", name)
		}
	}
	return nil
}

func validCopilotTokenLimit(value any) bool {
	switch v := value.(type) {
	case int:
		return v >= 0 && int64(v) <= math.MaxUint32
	case int64:
		return v >= 0 && v <= math.MaxUint32
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= math.MaxUint32 && math.Trunc(v) == v
	case json.Number:
		if f, err := v.Float64(); err == nil {
			return !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= math.MaxUint32 && math.Trunc(f) == f
		}
	}
	return false
}

func hasControlChars(value any) bool {
	switch v := value.(type) {
	case string:
		for _, r := range v {
			if unicode.IsControl(r) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if hasControlChars(item) {
				return true
			}
		}
	case map[string]any:
		for k, item := range v {
			if hasControlChars(k) || hasControlChars(item) {
				return true
			}
		}
	}
	return false
}
