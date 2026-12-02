package bridge

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
)

const (
	geminiSkipThoughtSignature = "skip_thought_signature_validator"
	maxCachedChatSignatures    = 1024
)

type chatSignatureStore struct {
	mu    sync.Mutex
	order []string
	items map[string]object
}

func (s *chatSignatureStore) record(callID string, extra object) {
	if s == nil || callID == "" || len(extra) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = map[string]object{}
	}
	if _, exists := s.items[callID]; !exists {
		if len(s.order) >= maxCachedChatSignatures {
			oldest := s.order[0]
			s.order = s.order[1:]
			delete(s.items, oldest)
		}
		s.order = append(s.order, callID)
	}
	s.items[callID] = clone(extra)
}

func (s *chatSignatureStore) get(callID string) object {
	if s == nil || callID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if extra, ok := s.items[callID]; ok {
		return clone(extra)
	}
	return nil
}

func isGeminiModel(model string) bool {
	name := model
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
		name = name[idx+1:]
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), "gemini-")
}

// Gemini 3+ enforces thought_signature on the first tool call of each assistant
// step in the current user turn on OpenAI-compatible Chat Completions endpoints.
func requiresGeminiThoughtSignature(model string) bool {
	name := model
	if idx := strings.LastIndexByte(name, '/'); idx >= 0 {
		name = name[idx+1:]
	}
	name = strings.ToLower(strings.TrimSpace(name))
	rest, ok := strings.CutPrefix(name, "gemini-")
	if !ok {
		return false
	}
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return false
	}
	major, err := strconv.Atoi(rest[:end])
	return err == nil && major >= 3
}

func fillGeminiThoughtSignatureFallback(chatBody object) int {
	if !requiresGeminiThoughtSignature(str(chatBody["model"])) {
		return 0
	}
	messages := arr(chatBody["messages"])
	if len(messages) == 0 {
		return 0
	}
	turnStart := 0
	for i := len(messages) - 1; i >= 0; i-- {
		if str(obj(messages[i])["role"]) == "user" {
			turnStart = i + 1
			break
		}
	}
	filled := 0
	for i := turnStart; i < len(messages); i++ {
		msg := obj(messages[i])
		if str(msg["role"]) != "assistant" {
			continue
		}
		calls := arr(msg["tool_calls"])
		if len(calls) == 0 {
			continue
		}
		first := obj(calls[0])
		if first == nil {
			continue
		}
		if str(nested(first, "extra_content", "google", "thought_signature")) != "" {
			continue
		}
		extra := obj(first["extra_content"])
		if extra == nil {
			extra = object{}
			first["extra_content"] = extra
		}
		google := obj(extra["google"])
		if google == nil {
			google = object{}
			extra["google"] = google
		}
		google["thought_signature"] = geminiSkipThoughtSignature
		filled++
	}
	return filled
}

func normalizeChatToolSchemas(body object) {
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
			params = object{"type": "object", "properties": object{}}
			fn["parameters"] = params
		}
		if str(params["type"]) == "" {
			params["type"] = "object"
		}
		if params["required"] == nil {
			delete(params, "required")
		}
		normalizeAntigravitySchema(params, true)
		if gemini {
			dropNonStringEnums(params)
		}
	}
}

var (
	schemaMapKeywords    = []string{"properties", "patternProperties", "dependentSchemas", "$defs", "definitions"}
	singleSchemaKeywords = []string{"items", "additionalProperties", "additionalItems", "contains", "not", "if", "then", "else", "propertyNames"}
	schemaListKeywords   = []string{"anyOf", "oneOf", "allOf", "prefixItems"}
)

// dropNonStringEnums walks schema-valued JSON Schema keywords and removes
// non-string enum arrays that Gemini's legacy OpenAPI functionDeclarations
// validator rejects with `enum[0] (TYPE_STRING)`.
func dropNonStringEnums(schema object) int {
	if schema == nil {
		return 0
	}
	rewritten := 0
	if rawEnum, ok := schema["enum"]; ok {
		if values := arr(rawEnum); values != nil {
			hasNonString := false
			stringsOnly := make([]any, 0, len(values))
			for _, v := range values {
				if _, ok := v.(string); ok {
					stringsOnly = append(stringsOnly, v)
				} else {
					hasNonString = true
				}
			}
			if hasNonString {
				rewritten++
				isStringNode := str(schema["type"]) == "string"
				if isStringNode && len(stringsOnly) > 0 {
					schema["enum"] = stringsOnly
				} else {
					delete(schema, "enum")
					if !isStringNode {
						parts := make([]string, 0, len(values))
						for _, v := range values {
							b, err := json.Marshal(v)
							if err == nil {
								parts = append(parts, string(b))
							}
						}
						if len(parts) > 0 {
							hint := "Allowed values: " + strings.Join(parts, ", ")
							if existing := strings.TrimSpace(str(schema["description"])); existing != "" {
								schema["description"] = existing + "\n" + hint
							} else {
								schema["description"] = hint
							}
						}
					}
				}
			}
		}
	}
	for _, key := range schemaMapKeywords {
		for _, child := range obj(schema[key]) {
			rewritten += dropNonStringEnums(obj(child))
		}
	}
	for _, key := range singleSchemaKeywords {
		if list := arr(schema[key]); list != nil {
			for _, child := range list {
				rewritten += dropNonStringEnums(obj(child))
			}
		} else {
			rewritten += dropNonStringEnums(obj(schema[key]))
		}
	}
	for _, key := range schemaListKeywords {
		for _, child := range arr(schema[key]) {
			rewritten += dropNonStringEnums(obj(child))
		}
	}
	return rewritten
}
