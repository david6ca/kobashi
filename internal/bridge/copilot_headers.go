package bridge

import (
	"encoding/json"
	"strings"
)

const subagentMarker = "__SUBAGENT_MARKER__"

func classifyCopilotRequest(path string, body []byte) (initiator, interactionType string) {
	initiator = "user"
	cleanPath := path
	if idx := strings.IndexByte(cleanPath, '?'); idx >= 0 {
		cleanPath = cleanPath[:idx]
	}
	if cleanPath == "/v1/responses/compact" || cleanPath == "/responses/compact" {
		return "agent", ""
	}
	isResponses := cleanPath == "/v1/responses" || cleanPath == "/responses"
	isChat := cleanPath == "/chat/completions" || cleanPath == "/v1/chat/completions"
	if !isResponses && !isChat {
		return initiator, ""
	}
	if len(body) == 0 {
		return initiator, ""
	}
	var payload object
	if json.Unmarshal(body, &payload) != nil || payload == nil {
		return initiator, ""
	}
	if hasCopilotSubagentMarker(payload) {
		return "agent", "conversation-subagent"
	}
	if isCopilotProbePayload(payload) {
		return "agent", ""
	}
	if isResponses {
		return classifyResponsesInitiator(payload), ""
	}
	return classifyChatInitiator(payload), ""
}

func classifyResponsesInitiator(payload object) string {
	input := payload["input"]
	if items := arr(input); len(items) > 0 {
		for i := len(items) - 1; i >= 0; i-- {
			if role, decided := responsesItemInitiator(items[i]); decided {
				return role
			}
		}
		return "user"
	}
	if item := obj(input); item != nil {
		if role, decided := responsesItemInitiator(item); decided {
			return role
		}
	}
	return "user"
}

func responsesItemInitiator(raw any) (string, bool) {
	item := obj(raw)
	if item == nil {
		return "", false
	}
	itemType := str(item["type"])
	if isResponsesCallOutputType(itemType) {
		return "agent", true
	}
	switch str(item["role"]) {
	case "user":
		return "user", true
	case "assistant", "system", "developer":
		return "", false
	}
	switch itemType {
	case "reasoning", "function_call", "custom_tool_call", "tool_search_call":
		return "", false
	}
	return "user", true
}

func isResponsesCallOutputType(itemType string) bool {
	if itemType == "" {
		return false
	}
	return strings.HasSuffix(itemType, "_call_output") || itemType == "tool_search_output"
}

func classifyChatInitiator(payload object) string {
	messages := arr(payload["messages"])
	if len(messages) == 0 {
		return "user"
	}
	last := obj(messages[len(messages)-1])
	if last == nil {
		return "user"
	}
	switch str(last["role"]) {
	case "tool", "assistant":
		return "agent"
	case "user":
		if parts := arr(last["content"]); len(parts) > 0 {
			for _, part := range parts {
				if str(obj(part)["type"]) == "tool_result" {
					return "agent"
				}
			}
		}
		return "user"
	default:
		return "user"
	}
}

func hasCopilotSubagentMarker(payload object) bool {
	for _, raw := range arr(payload["messages"]) {
		msg := obj(raw)
		if msg == nil || str(msg["role"]) != "user" {
			continue
		}
		return containsSubagentMarker(msg["content"])
	}
	for _, raw := range arr(payload["input"]) {
		item := obj(raw)
		if item == nil || str(item["role"]) != "user" {
			continue
		}
		return containsSubagentMarker(item["content"])
	}
	return false
}

func containsSubagentMarker(content any) bool {
	if text := str(content); text != "" {
		return strings.Contains(text, subagentMarker)
	}
	for _, part := range arr(content) {
		p := obj(part)
		if p == nil {
			continue
		}
		if strings.Contains(str(p["text"]), subagentMarker) {
			return true
		}
	}
	return false
}

func isCopilotProbePayload(payload object) bool {
	for _, raw := range arr(payload["tools"]) {
		tool := obj(raw)
		if tool == nil {
			continue
		}
		if str(tool["name"]) == probeTool || str(nested(tool, "function", "name")) == probeTool {
			return true
		}
	}
	return false
}
