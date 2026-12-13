package agui

import (
	"encoding/json"
	"fmt"
	"time"
)

// Event is one AG-UI 1.0 event object.
type Event map[string]any

// Run turns one assistant turn into AG-UI events.
// Text, reasoning, tool calls, steps, and activity stay separate streams.
type Run struct {
	threadID string
	runID    string
	itemID   string

	step     string
	spanOpen bool
	spanID   string

	reasonOpen bool
	reasonID   string
	reasonSeq  int

	textOpen bool
	textID   string
	textSeq  int

	tools map[string]*toolState
}

type toolState struct {
	name     string
	argsSent bool
	ended    bool
}

func NewRun(threadID, runID, itemID string) *Run {
	return &Run{
		threadID: threadID,
		runID:    runID,
		itemID:   itemID,
		tools:    map[string]*toolState{},
	}
}

func (r *Run) Start() []Event {
	return []Event{r.event("RUN_STARTED", map[string]any{
		"threadId":        r.threadID,
		"runId":           r.runID,
		"protocolVersion": "1.0",
	})}
}

func (r *Run) OnPhase(name string) []Event {
	if name == "" || name == r.step {
		return nil
	}
	var out []Event
	if r.step != "" {
		out = append(out, r.event("STEP_FINISHED", map[string]any{"stepName": r.step}))
	}
	r.step = name
	out = append(out, r.event("STEP_STARTED", map[string]any{"stepName": name}))
	out = append(out, r.event("ACTIVITY_SNAPSHOT", map[string]any{
		"messageId":    r.itemID + ":phase",
		"activityType": "phase",
		"content":      map[string]any{"name": name},
	}))
	return out
}

func (r *Run) OnThinking(delta string) []Event {
	if delta == "" {
		return nil
	}
	var out []Event
	out = append(out, r.endText()...)
	if !r.spanOpen {
		r.spanOpen = true
		r.spanID = r.itemID + ":reasoning"
		out = append(out, r.event("REASONING_START", map[string]any{"messageId": r.spanID}))
	}
	if !r.reasonOpen {
		r.reasonSeq++
		r.reasonID = fmt.Sprintf("%s:reasoning:%d", r.itemID, r.reasonSeq)
		r.reasonOpen = true
		out = append(out, r.event("REASONING_MESSAGE_START", map[string]any{
			"messageId": r.reasonID,
			"role":      "reasoning",
		}))
	}
	out = append(out, r.event("REASONING_MESSAGE_CONTENT", map[string]any{
		"messageId": r.reasonID,
		"delta":     delta,
	}))
	return out
}

func (r *Run) OnText(delta string) []Event {
	if delta == "" {
		return nil
	}
	var out []Event
	out = append(out, r.endReasoningMessage()...)
	if !r.textOpen {
		r.textSeq++
		r.textID = fmt.Sprintf("%s:text:%d", r.itemID, r.textSeq)
		r.textOpen = true
		out = append(out, r.event("TEXT_MESSAGE_START", map[string]any{
			"messageId": r.textID,
			"role":      "assistant",
		}))
	}
	out = append(out, r.event("TEXT_MESSAGE_CONTENT", map[string]any{
		"messageId": r.textID,
		"delta":     delta,
	}))
	return out
}

func (r *Run) OnToolStart(id, name string, args any) []Event {
	if id == "" {
		return nil
	}
	var out []Event
	out = append(out, r.endText()...)
	out = append(out, r.endReasoningMessage()...)
	st := r.tools[id]
	if st == nil {
		if name == "" {
			name = "tool"
		}
		st = &toolState{name: name}
		r.tools[id] = st
		out = append(out, r.event("TOOL_CALL_START", map[string]any{
			"toolCallId":      id,
			"toolCallName":    name,
			"parentMessageId": r.itemID,
		}))
	} else if name != "" {
		st.name = name
	}
	if !st.argsSent && args != nil {
		raw, err := json.Marshal(args)
		if err == nil && string(raw) != "null" && string(raw) != "{}" {
			st.argsSent = true
			out = append(out, r.event("TOOL_CALL_ARGS", map[string]any{
				"toolCallId": id,
				"delta":      string(raw),
			}))
		}
	}
	return out
}

func (r *Run) OnToolEnd(id, name string, args any, output string, isError bool) []Event {
	if id == "" {
		return nil
	}
	out := r.OnToolStart(id, name, args)
	st := r.tools[id]
	if st != nil && !st.argsSent && args != nil {
		raw, err := json.Marshal(args)
		if err == nil && string(raw) != "null" {
			st.argsSent = true
			out = append(out, r.event("TOOL_CALL_ARGS", map[string]any{
				"toolCallId": id,
				"delta":      string(raw),
			}))
		}
	}
	if st != nil && !st.ended {
		st.ended = true
		out = append(out, r.event("TOOL_CALL_END", map[string]any{"toolCallId": id}))
	}
	meta := r.meta()
	if isError {
		meta["isError"] = true
	}
	out = append(out, r.event("TOOL_CALL_RESULT", map[string]any{
		"messageId":  id + ":result",
		"toolCallId": id,
		"content":    output,
		"role":       "tool",
		"metadata":   meta,
	}))
	return out
}

func (r *Run) Finish(status, errText string) []Event {
	var out []Event
	out = append(out, r.endText()...)
	out = append(out, r.endReasoningMessage()...)
	if r.spanOpen {
		r.spanOpen = false
		out = append(out, r.event("REASONING_END", map[string]any{"messageId": r.spanID}))
	}
	if r.step != "" {
		out = append(out, r.event("STEP_FINISHED", map[string]any{"stepName": r.step}))
		r.step = ""
	}
	switch status {
	case "failed":
		if errText == "" {
			errText = "run failed"
		}
		out = append(out, r.event("RUN_ERROR", map[string]any{"message": errText}))
	case "stopped":
		out = append(out, r.event("RUN_FINISHED", map[string]any{
			"threadId": r.threadID,
			"runId":    r.runID,
			"outcome":  map[string]any{"type": "cancelled"},
		}))
	default:
		out = append(out, r.event("RUN_FINISHED", map[string]any{
			"threadId": r.threadID,
			"runId":    r.runID,
			"outcome":  map[string]any{"type": "success"},
		}))
	}
	return out
}

func (r *Run) endText() []Event {
	if !r.textOpen {
		return nil
	}
	r.textOpen = false
	return []Event{r.event("TEXT_MESSAGE_END", map[string]any{"messageId": r.textID})}
}

func (r *Run) endReasoningMessage() []Event {
	if !r.reasonOpen {
		return nil
	}
	r.reasonOpen = false
	return []Event{r.event("REASONING_MESSAGE_END", map[string]any{"messageId": r.reasonID})}
}

func (r *Run) event(kind string, fields map[string]any) Event {
	ev := Event{
		"type":      kind,
		"timestamp": time.Now().UnixMilli(),
	}
	if _, ok := fields["metadata"]; !ok {
		ev["metadata"] = r.meta()
	}
	for k, v := range fields {
		ev[k] = v
	}
	return ev
}

func (r *Run) meta() map[string]any {
	return map[string]any{"itemId": r.itemID}
}
