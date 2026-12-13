package proxy

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

func messagesToChat(body []byte, fallbackModel string) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, err
	}
	modelID, _ := in["model"].(string)
	if modelID == "" {
		modelID = fallbackModel
	}

	msgs := make([]any, 0, 8)
	if sys := systemText(in["system"]); sys != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sys})
	}

	rawMsgs, _ := in["messages"].([]any)
	for _, item := range rawMsgs {
		m, _ := item.(map[string]any)
		if m == nil {
			continue
		}
		role, _ := m["role"].(string)
		switch role {
		case "assistant":
			msg := map[string]any{"role": "assistant"}
			text, calls := assistantToChat(m["content"])
			if text != "" {
				msg["content"] = text
			} else if len(calls) > 0 {
				msg["content"] = nil
			} else {
				msg["content"] = ""
			}
			if len(calls) > 0 {
				msg["tool_calls"] = calls
			}
			msgs = append(msgs, msg)
		default:
			msgs = append(msgs, userToChat(role, m["content"])...)
		}
	}

	out := map[string]any{"model": modelID, "messages": msgs}
	if v, ok := in["max_tokens"].(float64); ok && v > 0 {
		out["max_tokens"] = int(v)
	}
	for _, key := range []string{"temperature", "top_p"} {
		if v, ok := in[key].(float64); ok {
			out[key] = v
		}
	}
	if stops, ok := in["stop_sequences"].([]any); ok && len(stops) > 0 {
		out["stop"] = stops
	}
	if tools := toolsToChat(in["tools"]); len(tools) > 0 {
		out["tools"] = tools
		if choice := toolChoiceToChat(in["tool_choice"]); choice != nil {
			out["tool_choice"] = choice
		}
	}
	if stream, ok := in["stream"].(bool); ok && stream {
		out["stream"] = true
	}
	return json.Marshal(out)
}

func systemText(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		var parts []string
		for _, raw := range t {
			blk, _ := raw.(map[string]any)
			if blk == nil {
				continue
			}
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		return strings.TrimSpace(strings.Join(parts, "\n\n"))
	default:
		return ""
	}
}

func assistantToChat(content any) (string, []any) {
	if s, ok := content.(string); ok {
		return strings.TrimSpace(s), nil
	}
	arr, _ := content.([]any)
	var parts []string
	var calls []any
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		case "tool_use":
			id, _ := blk["id"].(string)
			name, _ := blk["name"].(string)
			if name == "" {
				continue
			}
			args, err := json.Marshal(blk["input"])
			if err != nil || string(args) == "null" {
				args = []byte("{}")
			}
			calls = append(calls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      name,
					"arguments": string(args),
				},
			})
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n")), calls
}

func userToChat(role string, content any) []any {
	if s, ok := content.(string); ok {
		return []any{map[string]any{"role": role, "content": s}}
	}
	arr, _ := content.([]any)
	var texts []string
	var images []any
	var toolMsgs []any
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				texts = append(texts, s)
			}
		case "image":
			if u := imageToDataURL(blk["source"]); u != "" {
				images = append(images, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": u},
				})
			}
		case "tool_result":
			id, _ := blk["tool_use_id"].(string)
			out := blockText(blk["content"])
			if out == "" {
				out = "(no output)"
			}
			toolMsgs = append(toolMsgs, map[string]any{
				"role":         "tool",
				"tool_call_id": id,
				"content":      out,
			})
		}
	}
	if len(texts) > 0 || len(images) > 0 {
		if len(images) == 0 {
			toolMsgs = append(toolMsgs, map[string]any{"role": role, "content": strings.Join(texts, "\n")})
		} else {
			var parts []any
			if text := strings.TrimSpace(strings.Join(texts, "\n")); text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": text})
			}
			parts = append(parts, images...)
			toolMsgs = append(toolMsgs, map[string]any{"role": role, "content": parts})
		}
	}
	return toolMsgs
}

func imageToDataURL(source any) string {
	src, _ := source.(map[string]any)
	if src == nil {
		return ""
	}
	if u, _ := src["url"].(string); strings.HasPrefix(u, "https://") {
		return u
	}
	if strings.ToLower(fmt.Sprint(src["type"])) != "base64" {
		return ""
	}
	media, _ := src["media_type"].(string)
	data, _ := src["data"].(string)
	if media == "" || data == "" {
		return ""
	}
	if _, err := base64.StdEncoding.DecodeString(data); err != nil {
		return ""
	}
	return "data:" + media + ";base64," + data
}

func blockText(content any) string {
	if s, ok := content.(string); ok {
		return trimRunes(s, 8000)
	}
	arr, _ := content.([]any)
	var parts []string
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		case "image":
			parts = append(parts, "[screenshot]")
		}
	}
	return trimRunes(strings.TrimSpace(strings.Join(parts, "\n")), 8000)
}

func trimRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

func toolsToChat(v any) []any {
	rawTools, _ := v.([]any)
	tools := make([]any, 0, len(rawTools))
	for _, item := range rawTools {
		t, _ := item.(map[string]any)
		if t == nil {
			continue
		}
		name, _ := t["name"].(string)
		if name == "" {
			continue
		}
		schema, _ := t["input_schema"].(map[string]any)
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": t["description"],
				"parameters":  schema,
			},
		})
	}
	return tools
}

func toolChoiceToChat(v any) any {
	m, _ := v.(map[string]any)
	if m == nil {
		return nil
	}
	switch m["type"] {
	case "auto":
		return "auto"
	case "any":
		return "required"
	case "none":
		return "none"
	case "tool":
		if name, _ := m["name"].(string); name != "" {
			return map[string]any{"type": "function", "function": map[string]any{"name": name}}
		}
	}
	return nil
}

func chatToMessages(raw []byte) ([]byte, error) {
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	choices, _ := in["choices"].([]any)
	var content []any
	stopReason := "end_turn"
	if len(choices) > 0 {
		ch, _ := choices[0].(map[string]any)
		msg, _ := ch["message"].(map[string]any)
		if text, _ := msg["content"].(string); text != "" {
			content = append(content, map[string]any{"type": "text", "text": text})
		}
		if calls, ok := msg["tool_calls"].([]any); ok {
			for _, item := range calls {
				c, _ := item.(map[string]any)
				fn, _ := c["function"].(map[string]any)
				var args any
				if s, _ := fn["arguments"].(string); s != "" {
					if err := json.Unmarshal([]byte(s), &args); err != nil {
						args = map[string]any{"raw": s}
					}
				}
				if args == nil {
					args = map[string]any{}
				}
				content = append(content, map[string]any{
					"type":  "tool_use",
					"id":    c["id"],
					"name":  fn["name"],
					"input": args,
				})
			}
			if len(content) > 0 {
				stopReason = "tool_use"
			}
		}
		switch fmt.Sprint(ch["finish_reason"]) {
		case "length":
			stopReason = "max_tokens"
		case "tool_calls", "function_call":
			stopReason = "tool_use"
		}
	}
	if content == nil {
		content = []any{map[string]any{"type": "text", "text": ""}}
	}
	usage := map[string]any{}
	if u, ok := in["usage"].(map[string]any); ok {
		usage["input_tokens"] = intOf(u["prompt_tokens"])
		usage["output_tokens"] = intOf(u["completion_tokens"])
	}
	return json.Marshal(map[string]any{
		"id":            in["id"],
		"type":          "message",
		"role":          "assistant",
		"model":         in["model"],
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         usage,
	})
}

func intOf(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case json.Number:
		i, _ := n.Int64()
		return int(i)
	default:
		return 0
	}
}

type openAIToAnthropicStream struct {
	w         io.Writer
	started   bool
	closed    bool
	next      int
	cur       int
	curKind   string
	textOpen  bool
	stop      string
	inTok     int
	outTok    int
	toolOrder []int
	toolSeen  map[int]bool
	toolID    map[int]string
	toolName  map[int]string
	toolArgs  map[int]*strings.Builder
}

func (s *openAIToAnthropicStream) start(model string) {
	if s.started {
		return
	}
	s.started = true
	s.cur = -1
	s.toolSeen = map[int]bool{}
	s.toolID = map[int]string{}
	s.toolName = map[int]string{}
	s.toolArgs = map[int]*strings.Builder{}
	s.event("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            fmt.Sprintf("msg_%d", time.Now().UnixNano()),
			"type":          "message",
			"role":          "assistant",
			"model":         model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
}

func (s *openAIToAnthropicStream) consume(payload []byte) {
	var chunk map[string]any
	if json.Unmarshal(payload, &chunk) != nil {
		return
	}
	if u, ok := chunk["usage"].(map[string]any); ok {
		if n := intOf(u["prompt_tokens"]); n > 0 {
			s.inTok = n
		}
		if n := intOf(u["completion_tokens"]); n > 0 {
			s.outTok = n
		}
	}
	choices, _ := chunk["choices"].([]any)
	if len(choices) == 0 {
		return
	}
	ch, _ := choices[0].(map[string]any)
	if ch == nil {
		return
	}
	if fr, _ := ch["finish_reason"].(string); fr != "" {
		switch fr {
		case "length":
			s.stop = "max_tokens"
		case "tool_calls", "function_call":
			s.stop = "tool_use"
		default:
			s.stop = "end_turn"
		}
	}
	delta, _ := ch["delta"].(map[string]any)
	if delta == nil {
		return
	}
	if reason, _ := delta["reasoning_content"].(string); reason != "" {
		if s.curKind != "thinking" {
			s.closeBlock()
			s.cur = s.next
			s.next++
			s.curKind = "thinking"
			s.event("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         s.cur,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			})
		}
		s.event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": s.cur,
			"delta": map[string]any{"type": "thinking_delta", "thinking": reason},
		})
	}
	if text, _ := delta["content"].(string); text != "" {
		if !s.textOpen {
			s.closeBlock()
			s.cur = s.next
			s.next++
			s.curKind = "text"
			s.textOpen = true
			s.event("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         s.cur,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
		}
		s.event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": s.cur,
			"delta": map[string]any{"type": "text_delta", "text": text},
		})
	}
	if calls, ok := delta["tool_calls"].([]any); ok {
		for _, raw := range calls {
			c, _ := raw.(map[string]any)
			if c == nil {
				continue
			}
			idx := intOf(c["index"])
			if !s.toolSeen[idx] {
				s.toolSeen[idx] = true
				s.toolOrder = append(s.toolOrder, idx)
			}
			fn, _ := c["function"].(map[string]any)
			if id, _ := c["id"].(string); id != "" {
				s.toolID[idx] = id
			}
			if name, _ := fn["name"].(string); name != "" {
				s.toolName[idx] = name
			}
			if args, _ := fn["arguments"].(string); args != "" {
				b := s.toolArgs[idx]
				if b == nil {
					b = &strings.Builder{}
					s.toolArgs[idx] = b
				}
				b.WriteString(args)
			}
		}
	}
}

func (s *openAIToAnthropicStream) closeBlock() {
	if s.cur < 0 {
		return
	}
	s.event("content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": s.cur,
	})
	s.cur = -1
	s.curKind = ""
	s.textOpen = false
}

func (s *openAIToAnthropicStream) finish(errReason string) {
	if s.closed {
		return
	}
	s.closed = true
	s.closeBlock()
	for _, idx := range s.toolOrder {
		name := s.toolName[idx]
		if name == "" {
			continue
		}
		id := s.toolID[idx]
		if id == "" {
			id = fmt.Sprintf("toolu_%d_%d", time.Now().UnixNano(), idx)
		}
		block := s.next
		s.next++
		s.event("content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": block,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    id,
				"name":  name,
				"input": map[string]any{},
			},
		})
		args := "{}"
		if b := s.toolArgs[idx]; b != nil && b.String() != "" {
			args = b.String()
		}
		s.event("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": block,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": args},
		})
		s.event("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": block,
		})
	}
	stop := s.stop
	if stop == "" {
		if errReason == "error" {
			stop = "error"
		} else {
			stop = "end_turn"
		}
	}
	s.event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]any{"input_tokens": s.inTok, "output_tokens": s.outTok},
	})
	s.event("message_stop", map[string]any{"type": "message_stop"})
}

func (s *openAIToAnthropicStream) event(name string, payload map[string]any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, b)
	flush(s.w)
}
