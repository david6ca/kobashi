package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

// Codex always speaks Responses. Prefer that upstream protocol when available.
func chatOnly(model object) bool {
	eps := stringsOf(model["supported_endpoints"])
	return contains(eps, "/chat/completions") && !contains(eps, "/responses")
}

type chatToolNames map[string][2]string

func chatName(ns, name string) string {
	if ns == "" && len(name) <= 64 {
		return name
	}
	return "mb_" + digest([]string{ns, name})[:32]
}
func chatMessages(body object) (object, chatToolNames, localCustomTools, error) {
	return chatMessagesWithSignatures(body, nil)
}

func chatMessagesWithSignatures(body object, signatures *chatSignatureStore) (object, chatToolNames, localCustomTools, error) {
	b := clone(body)
	// Additional tools from the client are ordinary tool declarations on this wire.
	for _, raw := range arr(b["input"]) {
		if x := obj(raw); x["type"] == "additional_tools" {
			b["tools"] = append(arr(b["tools"]), arr(x["tools"])...)
		}
	}
	custom, err := prepareLocalCustomTools(b)
	if err != nil {
		return nil, nil, nil, err
	}
	names := chatToolNames{}
	out := object{"model": b["model"], "stream": true}
	msgs := []any{}
	tools := []any{}
	var add func([]any, string)
	add = func(items []any, ns string) {
		for _, raw := range items {
			t := obj(raw)
			switch t["type"] {
			case "namespace":
				add(arr(t["tools"]), str(t["name"]))
			case "function":
				n := str(t["name"])
				key := chatName(ns, n)
				if _, seen := names[key]; seen {
					continue
				}
				names[key] = [2]string{ns, n}
				fn := object{"name": key, "parameters": t["parameters"]}
				if d := t["description"]; d != nil {
					fn["description"] = d
				}
				tools = append(tools, object{"type": "function", "function": fn})
			}
		}
	}
	add(arr(b["tools"]), "")
	if len(tools) > 0 {
		out["tools"] = tools
		if ch := obj(b["tool_choice"]); ch != nil {
			out["tool_choice"] = object{"type": "function", "function": object{"name": chatName(str(ch["namespace"]), str(ch["name"]))}}
		} else if b["tool_choice"] != nil {
			out["tool_choice"] = b["tool_choice"]
		}
	}
	if v := b["max_output_tokens"]; v != nil {
		out["max_tokens"] = v
	}
	if v := nested(b, "reasoning", "effort"); v != nil {
		out["reasoning_effort"] = v
	}
	for _, k := range []string{"temperature", "top_p"} {
		if b[k] != nil {
			out[k] = b[k]
		}
	}
	if s := str(b["instructions"]); s != "" {
		msgs = append(msgs, object{"role": "system", "content": s})
	}
	if s, ok := b["input"].(string); ok {
		msgs = append(msgs, object{"role": "user", "content": s})
	}
	var pending object
	seenCallIDs := map[string]bool{}
	for _, raw := range arr(b["input"]) {
		x := obj(raw)
		switch str(x["type"]) {
		case "additional_tools", "reasoning", "compaction":
			continue
		case "function_call":
			callID := str(x["call_id"])
			if callID == "" {
				callID = str(x["id"])
			}
			if callID == "" {
				continue
			}
			if pending == nil {
				pending = object{"role": "assistant", "tool_calls": []any{}}
				msgs = append(msgs, pending)
			}
			seenCallIDs[callID] = true
			tc := object{"id": callID, "type": "function", "function": object{"name": chatName(str(x["namespace"]), str(x["name"])), "arguments": x["arguments"]}}
			if extra := obj(x["extra_content"]); len(extra) > 0 {
				tc["extra_content"] = clone(extra)
			} else if cached := signatures.get(callID); len(cached) > 0 {
				tc["extra_content"] = cached
			}
			pending["tool_calls"] = append(arr(pending["tool_calls"]), tc)
			continue
		case "tool_search_call":
			callID := str(x["call_id"])
			if callID == "" {
				continue
			}
			if pending == nil {
				pending = object{"role": "assistant", "tool_calls": []any{}}
				msgs = append(msgs, pending)
			}
			seenCallIDs[callID] = true
			args := x["arguments"]
			if _, ok := args.(string); !ok {
				args = string(jsonBytes(args))
			}
			tc := object{"id": callID, "type": "function", "function": object{"name": "tool_search", "arguments": args}}
			if cached := signatures.get(callID); len(cached) > 0 {
				tc["extra_content"] = cached
			}
			pending["tool_calls"] = append(arr(pending["tool_calls"]), tc)
			continue
		case "function_call_output", "tool_search_output":
			v := x["output"]
			if v == nil {
				v = x["tools"]
			}
			var text string
			if s, ok := v.(string); ok {
				text = s
			} else {
				text = string(jsonBytes(v))
			}
			callID := str(x["call_id"])
			if callID != "" && seenCallIDs[callID] {
				msgs = append(msgs, object{"role": "tool", "tool_call_id": callID, "content": text})
			} else {
				label := str(x["name"])
				if ns := str(x["namespace"]); ns != "" {
					if label != "" {
						label = ns + "/" + label
					} else {
						label = ns
					}
				}
				content := text
				if label != "" {
					content = fmt.Sprintf("[%s]\n%s", label, text)
				}
				msgs = append(msgs, object{"role": "user", "content": content})
			}
		case "message", "":
			role := str(x["role"])
			if role == "developer" {
				role = "system"
			}
			if role == "" {
				return nil, nil, nil, errors.New("missing message role")
			}
			content := x["content"]
			if parts := arr(content); parts != nil {
				items := []any{}
				var text strings.Builder
				onlyText := true
				for _, v := range parts {
					p := obj(v)
					switch p["type"] {
					case "input_text", "output_text", "text":
						text.WriteString(str(p["text"]))
						items = append(items, object{"type": "text", "text": p["text"]})
					case "refusal":
						text.WriteString(str(p["refusal"]))
						items = append(items, object{"type": "text", "text": p["refusal"]})
					case "input_image":
						onlyText = false
						items = append(items, object{"type": "image_url", "image_url": object{"url": p["image_url"]}})
					default:
						return nil, nil, nil, fmt.Errorf("unsupported chat content: %v", p["type"])
					}
				}
				if onlyText {
					content = text.String()
				} else {
					content = items
				}
			}
			msgs = append(msgs, object{"role": role, "content": content})
		default:
			return nil, nil, nil, fmt.Errorf("unsupported chat history: %v", x["type"])
		}
		pending = nil
	}
	out["messages"] = msgs
	normalizeChatToolSchemas(out)
	fillGeminiThoughtSignatureFallback(out)
	return out, names, custom, nil
}

// Reuse the same adapter for discovery probes and real inference.
func (a *App) codexChat(ctx context.Context, b object, retried *bool, payload *codexPayload) (*http.Response, error) {
	request, names, custom, err := chatMessagesWithSignatures(b, &a.chatSignatures)
	if err != nil {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(jsonBytes(object{"error": object{"message": err.Error(), "code": "invalid_request"}}))))}, nil
	}
	body := jsonBytes(request)
	if payload != nil && payload.prepare(b, len(body)) {
		request, names, custom, err = chatMessagesWithSignatures(b, &a.chatSignatures)
		if err != nil {
			return nil, err
		}
		body = jsonBytes(request)
		payload.record(ctx, len(body))
	}
	res, err := a.copilotWithRetry(ctx, "POST", "/chat/completions", body, retried)
	if err != nil || res.StatusCode != 200 {
		return res, err
	}
	if !strings.Contains(res.Header.Get("Content-Type"), "text/event-stream") {
		res.Body.Close()
		return nil, errors.New("expected a streaming Chat Completions response")
	}
	src := res.Body
	rd, wr := io.Pipe()
	res.Body = rd
	res.Header.Del("Content-Length")
	res.ContentLength = -1
	stream := b["stream"] == true
	if !stream {
		res.Header.Set("Content-Type", "application/json")
	}
	go func() {
		defer src.Close()
		_, err := chatEventsWithSignatures(src, wr, str(b["model"]), names, custom, stream, &a.chatSignatures)
		wr.CloseWithError(err)
	}()
	return res, nil
}

type chatCall struct {
	id, name     string
	args         strings.Builder
	extraContent object
}

func chatEvents(src io.Reader, w io.Writer, model string, names chatToolNames, custom localCustomTools, stream bool) (object, error) {
	return chatEventsWithSignatures(src, w, model, names, custom, stream, nil)
}

func chatEventsWithSignatures(src io.Reader, w io.Writer, model string, names chatToolNames, custom localCustomTools, stream bool, signatures *chatSignatureStore) (object, error) {
	id := "resp_" + rand.Text()
	seq := 0
	finish := ""
	calls := map[int]*chatCall{}
	var text strings.Builder
	var usage any
	emit := func(k string, v object) error {
		if !stream {
			return nil
		}
		v["type"] = k
		v["sequence_number"] = seq
		seq++
		_, e := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", k, jsonBytes(v))
		return e
	}
	result := object{"id": id, "object": "response", "model": model, "status": "in_progress", "output": []any{}}
	if e := emit("response.created", object{"response": result}); e != nil {
		return nil, e
	}
	msg := object{"type": "message", "role": "assistant", "id": "msg_" + rand.Text(), "content": []any{}, "status": "in_progress"}
	err := readSSE(src, func(e sseEvent) error {
		v, _ := e.data()
		if v == nil {
			return nil
		}
		if detail := parseError(v); detail != nil {
			return errors.New(str(detail["message"]))
		}
		if u := obj(v["usage"]); u != nil {
			usage = object{"input_tokens": u["prompt_tokens"], "output_tokens": u["completion_tokens"], "total_tokens": u["total_tokens"]}
		}
		for _, raw := range arr(v["choices"]) {
			c := obj(raw)
			if f := str(c["finish_reason"]); f != "" {
				finish = f
			}
			d := obj(c["delta"])
			if s := str(d["content"]); s != "" {
				if text.Len() == 0 {
					if e := emit("response.output_item.added", object{"item": msg, "output_index": 0}); e != nil {
						return e
					}
					if e := emit("response.content_part.added", object{"item_id": msg["id"], "output_index": 0, "content_index": 0, "part": object{"type": "output_text", "text": "", "annotations": []any{}}}); e != nil {
						return e
					}
				}
				text.WriteString(s)
				if e := emit("response.output_text.delta", object{"item_id": msg["id"], "content_index": 0, "output_index": 0, "delta": s}); e != nil {
					return e
				}
			}
			for _, raw := range arr(d["tool_calls"]) {
				t := obj(raw)
				idx := int(number(t["index"]))
				call := calls[idx]
				if call == nil {
					call = &chatCall{}
					calls[idx] = call
				}
				if s := str(t["id"]); s != "" {
					call.id = s
				}
				if extra := obj(t["extra_content"]); len(extra) > 0 {
					call.extraContent = clone(extra)
				}
				call.name += str(nested(t, "function", "name"))
				call.args.WriteString(str(nested(t, "function", "arguments")))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if finish == "" {
		return nil, io.ErrUnexpectedEOF
	}
	items := []any{}
	if text.Len() > 0 {
		part := object{"type": "output_text", "text": text.String(), "annotations": []any{}}
		msg["content"] = []any{part}
		msg["status"] = "completed"
		for _, event := range []struct {
			k string
			v object
		}{{"response.output_text.done", object{"item_id": msg["id"], "output_index": 0, "content_index": 0, "text": text.String()}}, {"response.content_part.done", object{"item_id": msg["id"], "output_index": 0, "content_index": 0, "part": part}}, {"response.output_item.done", object{"output_index": 0, "item": msg}}} {
			if err := emit(event.k, event.v); err != nil {
				return nil, err
			}
		}
		items = append(items, msg)
	}
	keys := []int{}
	for k := range calls {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		c := calls[k]
		if finish != "tool_calls" && finish != "stop" {
			break
		}
		if c.id == "" || c.name == "" {
			return nil, errors.New("incomplete chat tool call")
		}
		if len(c.extraContent) > 0 {
			signatures.record(c.id, c.extraContent)
		}
		key, ok := names[c.name]
		if !ok {
			return nil, fmt.Errorf("unknown chat tool: %s", c.name)
		}
		x := object{"type": "function_call", "id": "fc_" + rand.Text(), "name": key[1], "call_id": c.id, "arguments": "", "status": "in_progress"}
		if key[0] != "" {
			x["namespace"] = key[0]
		}
		field, ev := "arguments", "function_call_arguments"
		value := c.args.String()
		if custom[key] {
			x["type"] = "custom_tool_call"
			delete(x, "arguments")
			field, ev = "input", "custom_tool_call_input"
			x[field] = ""
			var e error
			value, e = localCustomInput(value)
			if e != nil {
				return nil, e
			}
		}
		idx := len(items)
		if err := emit("response.output_item.added", object{"output_index": idx, "item": x}); err != nil {
			return nil, err
		}
		if err := emit("response."+ev+".delta", object{"output_index": idx, "item_id": x["id"], "delta": value}); err != nil {
			return nil, err
		}
		if err := emit("response."+ev+".done", object{"output_index": idx, "item_id": x["id"], field: value}); err != nil {
			return nil, err
		}
		x[field] = value
		x["status"] = "completed"
		if err := emit("response.output_item.done", object{"output_index": idx, "item": x}); err != nil {
			return nil, err
		}
		items = append(items, x)
	}
	result["output"] = items
	result["status"] = "completed"
	if usage != nil {
		result["usage"] = usage
	}
	if finish != "stop" && finish != "tool_calls" {
		result["status"] = "incomplete"
		reason := finish
		if reason == "length" {
			reason = "max_output_tokens"
		}
		result["incomplete_details"] = object{"reason": reason}
	}
	if stream {
		err = emit("response."+str(result["status"]), object{"response": result})
	} else {
		_, err = w.Write(jsonBytes(result))
	}
	return result, err
}
