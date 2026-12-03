package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// EventKind identifies one incremental agent event. The control plane forwards
// these over WebSocket while a turn is still running.
type EventKind int

const (
	EventThinkingDelta EventKind = iota
	EventThinkingEnd
	EventTextDelta
	EventTextEnd
	EventToolStart
	EventToolEnd
)

// Event is one incremental update from a running turn.
type Event struct {
	Kind  EventKind
	Text  string
	Phase string // "commentary" for pre-tool assistant text, "final_answer" for terminal reply
	Step  Step
}

type streamBlock struct {
	kind string
	buf  strings.Builder
}

// turnParser turns the NDJSON stream emitted by turn.mjs into live events and a
// final Reply, aligned with T3 Code's ClaudeAdapterV2 stream/message parser.
type turnParser struct {
	sessionID string
	result    string
	err       error

	finalText    string
	fallbackText string
	thinking     []string

	steps     []Step
	stepIndex map[string]int

	streamMsgID          string
	streamSeq            int
	streamBlocks         map[int]*streamBlock
	streamedThinkingMsgs map[string]bool
	streamedTextMsgs     map[string]bool
	seenAssistantUUIDs   map[string]bool
	snapshotThinkMsgs    map[string]bool
	lastTurnHadTools     bool
}

func newTurnParser() *turnParser {
	return &turnParser{
		stepIndex:            map[string]int{},
		streamBlocks:         map[int]*streamBlock{},
		streamedThinkingMsgs: map[string]bool{},
		streamedTextMsgs:     map[string]bool{},
		seenAssistantUUIDs:   map[string]bool{},
		snapshotThinkMsgs:    map[string]bool{},
	}
}

func (p *turnParser) consumeLine(line []byte, emit func(Event)) error {
	line = bytesTrimSpace(line)
	if len(line) == 0 {
		return nil
	}
	var ev map[string]any
	if err := json.Unmarshal(line, &ev); err != nil {
		return nil // a non-JSON diagnostic line is not fatal
	}
	return p.consume(ev, emit)
}

func (p *turnParser) consume(ev map[string]any, emit func(Event)) error {
	if sid, _ := ev["session_id"].(string); sid != "" {
		p.sessionID = strings.ToLower(sid)
	} else if sid, _ := ev["sessionId"].(string); sid != "" {
		p.sessionID = strings.ToLower(sid)
	}
	// Ignore subagent frames for the root turn timeline/stream (matches !message.parent_tool_use_id).
	if hasParentToolUseID(ev) {
		return nil
	}
	switch ev["type"] {
	case "system":
		if sub, _ := ev["subtype"].(string); sub == "init" {
			if sid, _ := ev["session_id"].(string); sid != "" {
				p.sessionID = strings.ToLower(sid)
			}
		}
	case "stream_event":
		if raw, ok := ev["event"].(map[string]any); ok {
			p.consumeStream(raw, emit)
		}
	case "assistant":
		p.consumeAssistant(ev, emit)
	case "user":
		p.consumeUser(ev, emit)
	case "result":
		if text, _ := ev["result"].(string); strings.TrimSpace(text) != "" {
			p.result = text
		}
		if ev["is_error"] == true || ev["subtype"] == "error" {
			msg := strings.TrimSpace(p.result)
			if msg == "" {
				msg = "agent turn failed"
			}
			p.err = fmt.Errorf("%s", msg)
		}
	}
	return nil
}

func (p *turnParser) currentStreamKey() string {
	if p.streamMsgID != "" {
		return p.streamMsgID
	}
	return fmt.Sprintf("anon-%d", p.streamSeq)
}

func (p *turnParser) consumeStream(ev map[string]any, emit func(Event)) {
	switch ev["type"] {
	case "message_start":
		p.closeAllStreamBlocks(emit)
		p.streamSeq++
		p.streamMsgID = ""
		if msg, _ := ev["message"].(map[string]any); msg != nil {
			if id, _ := msg["id"].(string); id != "" {
				p.streamMsgID = id
			}
		}
	case "content_block_start":
		blk, _ := ev["content_block"].(map[string]any)
		if blk == nil {
			return
		}
		idx, hasIdx := intField(ev["index"])
		if !hasIdx {
			idx = -1
		}
		typ, _ := blk["type"].(string)
		switch typ {
		case "thinking":
			sb := &streamBlock{kind: "thinking"}
			p.streamBlocks[idx] = sb
			p.streamedThinkingMsgs[p.currentStreamKey()] = true
			if init, _ := blk["thinking"].(string); init != "" {
				sb.buf.WriteString(init)
				if emit != nil {
					emit(Event{Kind: EventThinkingDelta, Text: init})
				}
			}
		case "text":
			sb := &streamBlock{kind: "text"}
			p.streamBlocks[idx] = sb
			p.streamedTextMsgs[p.currentStreamKey()] = true
			if init, _ := blk["text"].(string); init != "" {
				sb.buf.WriteString(init)
				if emit != nil {
					emit(Event{Kind: EventTextDelta, Text: init})
				}
			}
		}
	case "content_block_delta":
		delta, _ := ev["delta"].(map[string]any)
		if delta == nil {
			return
		}
		idx, hasIdx := intField(ev["index"])
		var sb *streamBlock
		if hasIdx {
			sb = p.streamBlocks[idx]
		} else if len(p.streamBlocks) == 1 {
			for _, only := range p.streamBlocks {
				sb = only
			}
		}
		switch delta["type"] {
		case "thinking_delta":
			s, _ := delta["thinking"].(string)
			if s == "" {
				return
			}
			if sb == nil {
				sb = &streamBlock{kind: "thinking"}
				p.streamBlocks[idx] = sb
			}
			p.streamedThinkingMsgs[p.currentStreamKey()] = true
			sb.buf.WriteString(s)
			if emit != nil {
				emit(Event{Kind: EventThinkingDelta, Text: s})
			}
		case "text_delta":
			s, _ := delta["text"].(string)
			if s == "" {
				return
			}
			if sb == nil {
				sb = &streamBlock{kind: "text"}
				p.streamBlocks[idx] = sb
			}
			p.streamedTextMsgs[p.currentStreamKey()] = true
			sb.buf.WriteString(s)
			if emit != nil {
				emit(Event{Kind: EventTextDelta, Text: s})
			}
		}
	case "content_block_stop":
		idx, hasIdx := intField(ev["index"])
		if !hasIdx {
			p.closeAllStreamBlocks(emit)
			return
		}
		if sb, ok := p.streamBlocks[idx]; ok {
			p.finishStreamBlock(sb, emit)
			delete(p.streamBlocks, idx)
		}
	case "message_stop":
		p.closeAllStreamBlocks(emit)
	}
}

func (p *turnParser) finishStreamBlock(sb *streamBlock, emit func(Event)) {
	if sb == nil {
		return
	}
	text := sb.buf.String()
	switch sb.kind {
	case "thinking":
		if strings.TrimSpace(text) != "" {
			p.thinking = append(p.thinking, strings.TrimSpace(text))
		}
		if emit != nil {
			emit(Event{Kind: EventThinkingEnd})
		}
	case "text":
		if strings.TrimSpace(text) != "" {
			p.fallbackText = text
		}
		if emit != nil {
			emit(Event{Kind: EventTextEnd})
		}
	}
}

func (p *turnParser) closeAllStreamBlocks(emit func(Event)) {
	if len(p.streamBlocks) == 0 {
		return
	}
	keys := make([]int, 0, len(p.streamBlocks))
	for k := range p.streamBlocks {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		p.finishStreamBlock(p.streamBlocks[k], emit)
		delete(p.streamBlocks, k)
	}
}

func (p *turnParser) consumeAssistant(ev map[string]any, emit func(Event)) {
	msg, _ := ev["message"].(map[string]any)
	if msg == nil {
		return
	}
	if model, _ := msg["model"].(string); model == "<synthetic>" {
		return
	}
	if uuid, _ := ev["uuid"].(string); uuid != "" {
		if p.seenAssistantUUIDs[uuid] {
			return
		}
		p.seenAssistantUUIDs[uuid] = true
	}

	msgID, _ := msg["id"].(string)
	stopReason, _ := msg["stop_reason"].(string)
	thinking, text, calls := splitAssistantBlocks(msg["content"])

	p.closeAllStreamBlocks(emit)

	streamedThink := msgID != "" && p.streamedThinkingMsgs[msgID]
	if msgID == "" && len(p.streamedThinkingMsgs) > 0 && p.streamedThinkingMsgs[p.currentStreamKey()] {
		streamedThink = true
	}
	if thinking != "" {
		thinkKey := msgID
		if thinkKey == "" {
			thinkKey = fmt.Sprintf("snap-think-%d", len(p.thinking))
		}
		if !streamedThink && !p.snapshotThinkMsgs[thinkKey] {
			p.thinking = append(p.thinking, thinking)
			if emit != nil {
				emit(Event{Kind: EventThinkingDelta, Text: thinking})
				emit(Event{Kind: EventThinkingEnd})
			}
		}
		p.snapshotThinkMsgs[thinkKey] = true
	}

	isCommentary := stopReason == "tool_use" || len(calls) > 0
	phase := "final_answer"
	if isCommentary {
		phase = "commentary"
	} else if stopReason == "" && p.lastTurnHadTools {
		// Unannotated trailing assistant text after tools still acts as final answer.
		phase = "final_answer"
	}

	streamedTxt := msgID != "" && p.streamedTextMsgs[msgID]
	if msgID == "" && len(p.streamedTextMsgs) > 0 && p.streamedTextMsgs[p.currentStreamKey()] {
		streamedTxt = true
	}
	if text != "" {
		if isCommentary {
			if p.fallbackText == "" {
				p.fallbackText = text
			}
		} else {
			p.finalText = text
			p.fallbackText = text
		}
		if emit != nil && !streamedTxt {
			emit(Event{Kind: EventTextDelta, Text: text})
			emit(Event{Kind: EventTextEnd, Text: text, Phase: phase})
		} else if emit != nil && streamedTxt {
			emit(Event{Kind: EventTextEnd, Text: text, Phase: phase})
		}
	}

	for _, call := range calls {
		p.lastTurnHadTools = true
		if call.ID != "" {
			if _, seen := p.stepIndex[call.ID]; seen {
				continue
			}
		}
		p.steps = append(p.steps, call)
		idx := len(p.steps) - 1
		if call.ID != "" {
			p.stepIndex[call.ID] = idx
		}
		if emit != nil {
			emit(Event{Kind: EventToolStart, Step: p.steps[idx]})
		}
	}
}

func (p *turnParser) consumeUser(ev map[string]any, emit func(Event)) {
	msg, _ := ev["message"].(map[string]any)
	if msg == nil {
		return
	}
	results := toolResultBlocks(msg["content"])
	structured := ev["tool_use_result"]
	if structured == nil {
		structured = ev["toolUseResult"]
	}
	for i := range results {
		res := results[i]
		idx, ok := p.stepIndex[res.id]
		if !ok {
			continue
		}
		out := res.out
		if len(results) == 1 && structured != nil {
			if s := structuredToolOutputText(structured); s != "" && (out == "" || structuredHasCommandStreams(structured)) {
				out = trimStep(s)
			}
		}
		p.steps[idx].Output = out
		p.steps[idx].IsError = res.isErr
		if emit != nil {
			emit(Event{Kind: EventToolEnd, Step: p.steps[idx]})
		}
	}
}

func (p *turnParser) reply() Reply {
	text := p.finalText
	if strings.TrimSpace(p.result) != "" {
		text = p.result
	} else if strings.TrimSpace(text) == "" {
		text = p.fallbackText
	}
	return Reply{
		Text:      text,
		Thinking:  strings.Join(p.thinking, "\n\n"),
		SessionID: p.sessionID,
		Steps:     append([]Step(nil), p.steps...),
	}
}

type blockToolResult struct {
	id    string
	out   string
	isErr bool
}

func splitAssistantBlocks(content any) (thinking, text string, calls []Step) {
	if s, ok := content.(string); ok {
		return "", strings.TrimSpace(s), nil
	}
	arr, _ := content.([]any)
	var thinkParts, textParts []string
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "thinking":
			if s, _ := blk["thinking"].(string); strings.TrimSpace(s) != "" {
				thinkParts = append(thinkParts, s)
			}
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				textParts = append(textParts, s)
			}
		case "tool_use":
			id, _ := blk["id"].(string)
			name, _ := blk["name"].(string)
			calls = append(calls, Step{ID: id, Name: name, Args: blk["input"]})
		}
	}
	return strings.TrimSpace(strings.Join(thinkParts, "\n")), strings.TrimSpace(strings.Join(textParts, "\n")), calls
}

func toolResultBlocks(content any) []blockToolResult {
	arr, _ := content.([]any)
	var out []blockToolResult
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil || blk["type"] != "tool_result" {
			continue
		}
		id, _ := blk["tool_use_id"].(string)
		isErr, _ := blk["is_error"].(bool)
		out = append(out, blockToolResult{id: id, out: toolResultText(blk["content"]), isErr: isErr})
	}
	return out
}

func structuredHasCommandStreams(v any) bool {
	m, _ := v.(map[string]any)
	if m == nil {
		return false
	}
	_, hasOut := m["stdout"].(string)
	_, hasErr := m["stderr"].(string)
	return hasOut || hasErr
}

func structuredToolOutputText(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []any:
		return toolResultText(val)
	case map[string]any:
		stdout, hasOut := val["stdout"].(string)
		stderr, hasErr := val["stderr"].(string)
		if hasOut || hasErr {
			out := ""
			if strings.TrimSpace(stdout) != "" {
				out = stdout
			}
			errPart := ""
			if strings.TrimSpace(stderr) != "" {
				errPart = stderr
			}
			if out != "" && errPart != "" && !strings.HasSuffix(out, "\n") {
				return out + "\n" + errPart
			}
			if out != "" || errPart != "" {
				return out + errPart
			}
		}
		if c, ok := val["content"]; ok {
			if s := toolResultText(c); s != "" {
				return s
			}
		}
	}
	return ""
}

func hasParentToolUseID(ev map[string]any) bool {
	pid, _ := ev["parent_tool_use_id"].(string)
	return strings.TrimSpace(pid) != ""
}

func intField(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

func bytesTrimSpace(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\t' || b[start] == '\r' || b[start] == '\n') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\t' || b[end-1] == '\r' || b[end-1] == '\n') {
		end--
	}
	return b[start:end]
}
