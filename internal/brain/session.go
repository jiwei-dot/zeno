package brain

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const transcriptName = "transcript.jsonl"

// SessionSummary is one saved conversation for the sidebar.
type SessionSummary struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Current bool      `json:"current"`
	Updated time.Time `json:"updated"`
}

// Sessions lists the user's conversations, newest first.
func (m *Manager) Sessions(userID string) []SessionSummary {
	current := m.readCurrentSessionID(userID)
	root := filepath.Join(m.userBrainDir(userID), "sessions")
	entries, err := os.ReadDir(root)
	if err != nil {
		return []SessionSummary{}
	}
	out := make([]SessionSummary, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || !validSessionID(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dir := filepath.Join(root, e.Name())
		updated := info.ModTime()
		if st, err := os.Stat(filepath.Join(dir, transcriptName)); err == nil {
			updated = st.ModTime()
		}
		out = append(out, SessionSummary{
			ID:      e.Name(),
			Title:   sessionTitle(dir),
			Current: e.Name() == current,
			Updated: updated.UTC(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Updated.After(out[j].Updated)
	})
	return out
}

// OpenSession points the user at one of their existing conversations.
func (m *Manager) OpenSession(userID, id string) error {
	if !validSessionID(id) {
		return fmt.Errorf("unknown session")
	}
	dir := m.sessionDir(userID, id)
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return fmt.Errorf("unknown session")
	}
	pointer := m.currentSessionFile(userID)
	if err := os.MkdirAll(filepath.Dir(pointer), 0o755); err != nil {
		return err
	}
	return os.WriteFile(pointer, []byte(id+"\n"), 0o600)
}

func (m *Manager) skillDirs(userID string) []string {
	return []string{
		m.skillsDir,
		filepath.Join(m.userBrainDir(userID), "skills"),
	}
}

func sessionTitle(dir string) string {
	msgs, err := parseClaudeTranscript(filepath.Join(dir, transcriptName))
	if err != nil {
		return "新对话"
	}
	for _, msg := range msgs {
		if msg.Role == "user" && strings.TrimSpace(msg.Text) != "" {
			return trimTitle(msg.Text)
		}
	}
	return "新对话"
}

func trimTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > 28 {
		return string(runes[:28]) + "…"
	}
	return s
}

func parseClaudeTranscript(path string) ([]HistoryMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []HistoryMessage{}, nil
		}
		return nil, err
	}
	defer f.Close()

	msgs := make([]HistoryMessage, 0, 16)
	calls := map[string]struct{ msg, call int }{}
	// Group consecutive split JSONL rows sharing the same message.id within a turn.
	lastMsgID := ""

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		typ, msgObj, id, ok := isClaudeConversationEntry(entry)
		if !ok {
			continue
		}
		ts, _ := entry["timestamp"].(string)
		switch typ {
		case "user":
			text, results := splitUserContent(msgObj["content"])
			structured := entry["toolUseResult"]
			if structured == nil {
				structured = entry["tool_use_result"]
			}
			for _, res := range results {
				ref, ok := calls[res.id]
				if !ok || ref.msg >= len(msgs) {
					continue
				}
				out := res.out
				if len(results) == 1 && structured != nil {
					if s := structuredTranscriptToolText(structured); s != "" && (out == "" || structuredTranscriptHasCommandStreams(structured)) {
						out = trimRunes(strings.TrimSpace(s), 4000)
					}
				}
				msgs[ref.msg].ToolCalls[ref.call].Output = out
				msgs[ref.msg].ToolCalls[ref.call].IsError = res.isErr
				msgs[ref.msg].ToolCalls[ref.call].Done = true
				if ts != "" {
					msgs[ref.msg].ToolCalls[ref.call].Timestamp = ts
				}
			}
			if strings.TrimSpace(text) == "" || isLocalCommandTranscriptText(text) {
				continue
			}
			lastMsgID = ""
			msgs = append(msgs, HistoryMessage{ID: id, Role: "user", Text: text, Timestamp: ts})
		case "assistant":
			if model, _ := msgObj["model"].(string); model == "<synthetic>" {
				continue
			}
			if entry["isApiErrorMessage"] == true {
				continue
			}
			thinking, text, tc := splitAssistantContent(msgObj["content"], ts)
			if thinking == "" && text == "" && len(tc) == 0 {
				continue
			}
			stopReason, _ := msgObj["stop_reason"].(string)
			msgID, _ := msgObj["id"].(string)

			if msgID != "" && msgID == lastMsgID && len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" {
				dst := &msgs[len(msgs)-1]
				if thinking != "" {
					if dst.Thinking != "" {
						dst.Thinking += "\n\n" + thinking
					} else {
						dst.Thinking = thinking
					}
				}
				if text != "" {
					if dst.Text != "" {
						dst.Text += "\n\n" + text
					} else {
						dst.Text = text
					}
				}
				if stopReason != "" {
					dst.StopReason = stopReason
				}
				if ts != "" {
					dst.Timestamp = ts
				}
				msgIdx := len(msgs) - 1
				for _, c := range tc {
					callIdx := len(dst.ToolCalls)
					dst.ToolCalls = append(dst.ToolCalls, c)
					if c.ID != "" {
						calls[c.ID] = struct{ msg, call int }{msgIdx, callIdx}
					}
				}
				continue
			}

			hm := HistoryMessage{
				ID:         id,
				Role:       "assistant",
				Thinking:   thinking,
				Text:       text,
				StopReason: stopReason,
				ToolCalls:  tc,
				Timestamp:  ts,
			}
			idx := len(msgs)
			msgs = append(msgs, hm)
			lastMsgID = msgID
			for i, c := range hm.ToolCalls {
				if c.ID != "" {
					calls[c.ID] = struct{ msg, call int }{idx, i}
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	annotateTurnPhases(msgs)
	return msgs, nil
}

// isClaudeConversationEntry matches T3 Code's isClaudeTranscriptConversationLine
// and metadata filters (isSidechain, teamName, isMeta, parent_tool_use_id, etc.).
func isClaudeConversationEntry(entry map[string]any) (typ string, msgObj map[string]any, uuid string, ok bool) {
	typ, _ = entry["type"].(string)
	if typ != "user" && typ != "assistant" {
		return "", nil, "", false
	}
	uuid, _ = entry["uuid"].(string)
	if uuid == "" {
		return "", nil, "", false
	}
	if entry["isMeta"] == true || entry["isSidechain"] == true ||
		entry["isCompactSummary"] == true || entry["isVisibleInTranscriptOnly"] == true ||
		entry["isReplay"] == true {
		return "", nil, "", false
	}
	if team, _ := entry["teamName"].(string); strings.TrimSpace(team) != "" {
		return "", nil, "", false
	}
	if pid, _ := entry["parent_tool_use_id"].(string); strings.TrimSpace(pid) != "" {
		return "", nil, "", false
	}
	msgObj, _ = entry["message"].(map[string]any)
	if msgObj == nil {
		return "", nil, "", false
	}
	switch content := msgObj["content"].(type) {
	case []any:
		_ = content
		return typ, msgObj, uuid, true
	case string:
		if typ == "user" {
			return typ, msgObj, uuid, true
		}
	}
	return "", nil, "", false
}

func isLocalCommandTranscriptText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return strings.HasPrefix(trimmed, "<local-command-stdout>") ||
		strings.HasPrefix(trimmed, "<command-name>") ||
		strings.HasPrefix(trimmed, "<local-command-caveat>")
}

// annotateTurnPhases marks pre-tool narration vs final_answer per user prompt turn,
// matching T3 Code's isClaudeTranscriptTurnEnd (stop_reason string != "tool_use").
func annotateTurnPhases(msgs []HistoryMessage) {
	turnStart := 0
	markTurn := func(start, end int) {
		if start >= end {
			return
		}
		lastTools := -1
		for i := start; i < end; i++ {
			if msgs[i].Role == "assistant" && len(msgs[i].ToolCalls) > 0 {
				lastTools = i
			}
		}
		finalIdx := -1
		for i := end - 1; i >= start; i-- {
			if msgs[i].Role != "assistant" || strings.TrimSpace(msgs[i].Text) == "" {
				continue
			}
			if i <= lastTools || msgs[i].StopReason == "tool_use" || len(msgs[i].ToolCalls) > 0 {
				continue
			}
			// If stop_reason is present and != "tool_use", it's definitively terminal;
			// if absent on trailing text after all tools, treat it as terminal too.
			finalIdx = i
			break
		}
		for i := start; i < end; i++ {
			if msgs[i].Role != "assistant" || strings.TrimSpace(msgs[i].Text) == "" {
				continue
			}
			if i == finalIdx {
				msgs[i].Phase = "final_answer"
			} else {
				msgs[i].Phase = "commentary"
			}
		}
	}
	for i := 0; i < len(msgs); i++ {
		if msgs[i].Role == "user" {
			markTurn(turnStart, i)
			turnStart = i + 1
		}
	}
	markTurn(turnStart, len(msgs))
}

type toolResult struct {
	id    string
	out   string
	isErr bool
}

func splitUserContent(content any) (string, []toolResult) {
	if s, ok := content.(string); ok {
		return strings.TrimSpace(s), nil
	}
	arr, _ := content.([]any)
	var text []string
	var results []toolResult
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				text = append(text, s)
			}
		case "tool_result":
			id, _ := blk["tool_use_id"].(string)
			isErr, _ := blk["is_error"].(bool)
			results = append(results, toolResult{id: id, out: blockText(blk["content"]), isErr: isErr})
		}
	}
	return strings.TrimSpace(strings.Join(text, "\n")), results
}

func splitAssistantContent(content any, ts string) (thinking, text string, calls []HistoryToolCall) {
	if s, ok := content.(string); ok {
		return "", strings.TrimSpace(s), nil
	}
	arr, _ := content.([]any)
	var think, parts []string
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "thinking":
			if s, _ := blk["thinking"].(string); strings.TrimSpace(s) != "" {
				think = append(think, s)
			}
		case "text":
			if s, _ := blk["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		case "tool_use":
			id, _ := blk["id"].(string)
			name, _ := blk["name"].(string)
			calls = append(calls, HistoryToolCall{ID: id, Name: name, Args: blk["input"], Timestamp: ts})
		}
	}
	return strings.TrimSpace(strings.Join(think, "\n")), strings.TrimSpace(strings.Join(parts, "\n")), calls
}

func structuredTranscriptHasCommandStreams(v any) bool {
	m, _ := v.(map[string]any)
	if m == nil {
		return false
	}
	_, hasOut := m["stdout"].(string)
	_, hasErr := m["stderr"].(string)
	return hasOut || hasErr
}

func structuredTranscriptToolText(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case []any:
		return blockText(val)
	case map[string]any:
		stdout, hasOut := val["stdout"].(string)
		stderr, hasErr := val["stderr"].(string)
		if hasOut || hasErr {
			out, errPart := "", ""
			if strings.TrimSpace(stdout) != "" {
				out = stdout
			}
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
			if s := blockText(c); s != "" {
				return s
			}
		}
	}
	return ""
}

func blockText(content any) string {
	if s, ok := content.(string); ok {
		return trimRunes(s, 4000)
	}
	arr, _ := content.([]any)
	var parts []string
	sawImage := false
	for _, raw := range arr {
		blk, _ := raw.(map[string]any)
		if blk == nil {
			continue
		}
		switch blk["type"] {
		case "text":
			if s, _ := blk["text"].(string); s != "" {
				parts = append(parts, s)
			}
		case "image":
			sawImage = true
		}
	}
	if sawImage && len(parts) == 0 {
		parts = append(parts, "[screenshot captured]")
	}
	return trimRunes(strings.TrimSpace(strings.Join(parts, "\n")), 4000)
}

func trimRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "\n… [truncated]"
}
