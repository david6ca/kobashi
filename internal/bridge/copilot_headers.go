package bridge

import (
	"bytes"
	"encoding/json"
	"strings"
)

const subagentMarker = "__SUBAGENT_MARKER__"

var (
	subagentMarkerBytes = []byte(subagentMarker)
	probeToolBytes      = []byte(probeTool)
	pngDataPrefixBytes  = []byte(pngDataPrefix)
)

type copilotRequestHeader struct {
	Stream   bool            `json:"stream"`
	Input    json.RawMessage `json:"input"`
	Messages json.RawMessage `json:"messages"`
	Tools    json.RawMessage `json:"tools"`
}

type responsesHeaderItem struct {
	Type    string          `json:"type"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type chatHeaderItem struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type toolHeaderItem struct {
	Name     string `json:"name"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}

func classifyCopilotRequest(path string, body []byte) (initiator, interactionType string) {
	_, initiator, interactionType = inspectCopilotRequest(path, body)
	return initiator, interactionType
}

func inspectCopilotRequest(path string, body []byte) (stream bool, initiator, interactionType string) {
	initiator = "user"
	if len(body) == 0 {
		cleanPath := path
		if idx := strings.IndexByte(cleanPath, '?'); idx >= 0 {
			cleanPath = cleanPath[:idx]
		}
		if cleanPath == "/v1/responses/compact" || cleanPath == "/responses/compact" {
			return false, "agent", ""
		}
		return false, initiator, ""
	}
	var hdr copilotRequestHeader
	if json.Unmarshal(body, &hdr) != nil {
		return false, initiator, ""
	}
	stream = hdr.Stream
	cleanPath := path
	if idx := strings.IndexByte(cleanPath, '?'); idx >= 0 {
		cleanPath = cleanPath[:idx]
	}
	if cleanPath == "/v1/responses/compact" || cleanPath == "/responses/compact" {
		return stream, "agent", ""
	}
	isResponses := cleanPath == "/v1/responses" || cleanPath == "/responses"
	isChat := cleanPath == "/chat/completions" || cleanPath == "/v1/chat/completions"
	if !isResponses && !isChat {
		return stream, initiator, ""
	}
	if bytes.Contains(body, subagentMarkerBytes) && hasCopilotSubagentMarkerRaw(hdr.Messages, hdr.Input) {
		return stream, "agent", "conversation-subagent"
	}
	if bytes.Contains(body, probeToolBytes) && isCopilotProbePayloadRaw(hdr.Tools) {
		return stream, "agent", ""
	}
	if isResponses {
		return stream, classifyResponsesInitiatorRaw(hdr.Input), ""
	}
	return stream, classifyChatInitiatorRaw(hdr.Messages), ""
}

func classifyResponsesInitiatorRaw(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "user"
	}
	if trimmed[0] == '[' {
		var items []responsesHeaderItem
		if json.Unmarshal(trimmed, &items) == nil && len(items) > 0 {
			for i := len(items) - 1; i >= 0; i-- {
				if role, decided := responsesHeaderItemInitiator(items[i]); decided {
					return role
				}
			}
			return "user"
		}
	} else if trimmed[0] == '{' {
		var item responsesHeaderItem
		if json.Unmarshal(trimmed, &item) == nil {
			if role, decided := responsesHeaderItemInitiator(item); decided {
				return role
			}
		}
	}
	return "user"
}

func responsesHeaderItemInitiator(item responsesHeaderItem) (string, bool) {
	if isResponsesCallOutputType(item.Type) {
		return "agent", true
	}
	switch item.Role {
	case "user":
		return "user", true
	case "assistant", "system", "developer":
		return "", false
	}
	switch item.Type {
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

func classifyChatInitiatorRaw(raw json.RawMessage) string {
	var messages []chatHeaderItem
	if len(raw) == 0 || json.Unmarshal(raw, &messages) != nil || len(messages) == 0 {
		return "user"
	}
	last := messages[len(messages)-1]
	switch last.Role {
	case "tool", "assistant":
		return "agent"
	case "user":
		trimmed := bytes.TrimSpace(last.Content)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			var parts []struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(trimmed, &parts) == nil {
				for _, part := range parts {
					if part.Type == "tool_result" {
						return "agent"
					}
				}
			}
		}
		return "user"
	default:
		return "user"
	}
}

func hasCopilotSubagentMarkerRaw(messagesRaw, inputRaw json.RawMessage) bool {
	if len(messagesRaw) > 0 {
		var messages []chatHeaderItem
		if json.Unmarshal(messagesRaw, &messages) == nil {
			for _, msg := range messages {
				if msg.Role != "user" {
					continue
				}
				return containsSubagentMarkerRaw(msg.Content)
			}
		}
	}
	if len(inputRaw) > 0 {
		var items []responsesHeaderItem
		if json.Unmarshal(inputRaw, &items) == nil {
			for _, item := range items {
				if item.Role != "user" {
					continue
				}
				return containsSubagentMarkerRaw(item.Content)
			}
		}
	}
	return false
}

func containsSubagentMarkerRaw(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !bytes.Contains(trimmed, subagentMarkerBytes) {
		return false
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) == nil {
			return strings.Contains(text, subagentMarker)
		}
		return false
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			for _, part := range parts {
				if strings.Contains(part.Text, subagentMarker) {
					return true
				}
			}
		}
	}
	return false
}

func isCopilotProbePayloadRaw(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var tools []toolHeaderItem
	if json.Unmarshal(raw, &tools) != nil {
		return false
	}
	for _, tool := range tools {
		if tool.Name == probeTool || tool.Function.Name == probeTool {
			return true
		}
	}
	return false
}
