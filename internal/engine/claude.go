package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
)

// ClaudeAdapter executes turns via the official Claude CLI
// (`claude -p --output-format stream-json`) in an isolated per-thread HOME
// whose MCP config exposes only the cloud_computer server.
type ClaudeAdapter struct {
	cfg config.Config
}

func NewClaudeAdapter(cfg config.Config) *ClaudeAdapter {
	return &ClaudeAdapter{cfg: cfg}
}

func (a *ClaudeAdapter) Kind() model.EngineKind { return model.EngineClaude }

func (a *ClaudeAdapter) Available() bool {
	return a.cfg.ClaudeBin != ""
}

func (a *ClaudeAdapter) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if !a.Available() {
		return TurnResult{}, fmt.Errorf("claude binary is not configured or installed")
	}

	threadKey := strings.TrimSpace(req.Thread.ID)
	if threadKey == "" {
		threadKey = "ephemeral"
	}
	// Dedicated per-thread HOME so Claude never reads host ~/.claude settings,
	// CLAUDE.md, plugins, hooks, or skills. host_login only links credentials.
	isoHome := filepath.Join(a.cfg.DataDir, "runtime", "claude-home", threadKey)
	turnCwd := filepath.Join(isoHome, "work")
	claudeHomeDir := filepath.Join(isoHome, ".claude")
	if err := os.MkdirAll(turnCwd, 0o700); err != nil {
		return TurnResult{}, err
	}
	if err := os.MkdirAll(claudeHomeDir, 0o700); err != nil {
		return TurnResult{}, err
	}
	if req.Profile.AuthMode == model.AuthModeHostLogin {
		if realHome, err := os.UserHomeDir(); err == nil && realHome != "" {
			srcCreds := filepath.Join(realHome, ".claude", ".credentials.json")
			dstCreds := filepath.Join(claudeHomeDir, ".credentials.json")
			if _, err := os.Stat(srcCreds); err == nil {
				if target, err := os.Readlink(dstCreds); err != nil || target != srcCreds {
					_ = os.Remove(dstCreds)
					_ = os.Symlink(srcCreds, dstCreds)
				}
			}
			srcCfg := filepath.Join(realHome, ".claude.json")
			dstCfg := filepath.Join(isoHome, ".claude.json")
			if _, err := os.Stat(srcCfg); err == nil {
				if target, err := os.Readlink(dstCfg); err != nil || target != srcCfg {
					_ = os.Remove(dstCfg)
					_ = os.Symlink(srcCfg, dstCfg)
				}
			}
		}
	}

	mcpCfgPath := filepath.Join(claudeHomeDir, "mcp-"+req.TurnID+".json")
	mcpCfg := map[string]any{
		"mcpServers": map[string]any{
			"cloud_computer": map[string]any{
				"type": "http",
				"url":  req.MCPURL,
				"headers": map[string]string{
					"Authorization": "Bearer " + req.LeaseToken,
				},
			},
		},
	}
	raw, err := json.Marshal(mcpCfg)
	if err != nil {
		return TurnResult{}, err
	}
	if err := os.WriteFile(mcpCfgPath, raw, 0o600); err != nil {
		return TurnResult{}, err
	}
	defer os.Remove(mcpCfgPath)

	args := []string{
		"-p", req.Prompt,
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--restricted",
		"--tools", "",
		"--setting-sources", "",
		"--strict-mcp-config",
		"--mcp-config", mcpCfgPath,
		"--permission-mode", "bypassPermissions",
		"--system-prompt", cloudComputerInstructions,
	}
	if req.Profile.ModelID != "" && req.Profile.ModelID != "default" {
		args = append(args, "--model", req.Profile.ModelID)
	}
	if req.ProviderThreadID != "" {
		if entries, err := os.ReadDir(filepath.Join(claudeHomeDir, "projects")); err == nil && len(entries) > 0 {
			args = append(args, "--resume", req.ProviderThreadID)
		}
	}

	cmd := exec.CommandContext(ctx, a.cfg.ClaudeBin, args...)
	cmd.Dir = turnCwd
	overrides := map[string]string{
		"HOME":            isoHome,
		"XDG_CONFIG_HOME": filepath.Join(isoHome, ".config"),
		"XDG_DATA_HOME":   filepath.Join(isoHome, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(isoHome, ".cache"),
	}
	if req.Profile.AuthMode == model.AuthModeAPIKey {
		overrides["ANTHROPIC_BASE_URL"] = req.ProxyURL
		overrides["ANTHROPIC_API_KEY"] = req.LeaseToken
	}
	env := replaceEnvVars(os.Environ(), overrides)
	if req.Profile.AuthMode == model.AuthModeHostLogin {
		env = withoutEnvKeys(env, "ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY")
	}
	cmd.Env = env

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return TurnResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return TurnResult{}, fmt.Errorf("start claude: %w", err)
	}

	p := &claudeStreamParser{}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), 32<<20)
	for sc.Scan() {
		p.consumeLine(sc.Bytes(), req.Emit)
	}
	scanErr := sc.Err()
	waitErr := cmd.Wait()

	res := TurnResult{
		ProviderThreadID: p.sessionID,
		Text:             p.text.String(),
		Thinking:         p.thinking.String(),
		Steps:            p.steps,
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if p.err != nil {
		return res, p.err
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		return res, fmt.Errorf("claude turn failed: %s", msg)
	}
	if scanErr != nil {
		return res, scanErr
	}
	return res, nil
}

func withoutEnvKeys(env []string, keys ...string) []string {
	drop := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		drop[k] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, hit := drop[k]; hit {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}

type claudeStreamParser struct {
	sessionID     string
	text          strings.Builder
	thinking      strings.Builder
	steps         []model.ToolStep
	stepIdx       map[string]int
	err           error
	sawThinkDelta bool
	sawTextDelta  bool
}

func (p *claudeStreamParser) consumeLine(raw []byte, emit func(StreamEvent)) {
	var ev map[string]any
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	if sid, _ := ev["session_id"].(string); sid != "" {
		p.sessionID = sid
	}
	if p.stepIdx == nil {
		p.stepIdx = make(map[string]int)
	}
	switch ev["type"] {
	case "error":
		msg, _ := ev["message"].(string)
		if msg == "" {
			if eObj, ok := ev["error"].(map[string]any); ok {
				msg, _ = eObj["message"].(string)
			} else if s, ok := ev["error"].(string); ok {
				msg = s
			}
		}
		if msg == "" {
			msg = "claude turn failed"
		}
		p.err = fmt.Errorf("%s", msg)

	case "stream_event":
		inner, _ := ev["event"].(map[string]any)
		if inner == nil {
			return
		}
		switch inner["type"] {
		case "message_start":
			p.sawThinkDelta = false
			p.sawTextDelta = false
		case "content_block_start":
			block, _ := inner["content_block"].(map[string]any)
			if block == nil {
				return
			}
			switch block["type"] {
			case "thinking":
				if emit != nil {
					emit(StreamEvent{Kind: EventPhase, Text: "thinking"})
				}
			case "tool_use":
				st := p.upsertToolStep(block["id"], block["name"], block["input"])
				if emit != nil {
					emit(StreamEvent{Kind: EventToolStart, Step: st})
				}
			}
		case "content_block_delta":
			delta, _ := inner["delta"].(map[string]any)
			if delta == nil {
				return
			}
			switch delta["type"] {
			case "thinking_delta":
				if s, _ := delta["thinking"].(string); s != "" {
					if extra, ok := uniqueAppend(&p.thinking, s); ok {
						p.sawThinkDelta = true
						if emit != nil {
							emit(StreamEvent{Kind: EventThinkingDelta, Text: extra})
						}
					}
				}
			case "text_delta":
				if s, _ := delta["text"].(string); s != "" {
					if extra, ok := uniqueAppend(&p.text, s); ok {
						p.sawTextDelta = true
						if emit != nil {
							emit(StreamEvent{Kind: EventTextDelta, Text: extra})
						}
					}
				}
			}
		}

	case "assistant":
		msg, _ := ev["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, rawBlk := range content {
			blk, _ := rawBlk.(map[string]any)
			if blk == nil {
				continue
			}
			switch blk["type"] {
			case "thinking":
				s, _ := blk["thinking"].(string)
				if s == "" {
					s, _ = blk["text"].(string)
				}
				if extra, ok := uniqueAppend(&p.thinking, s); ok {
					p.sawThinkDelta = true
					if emit != nil {
						emit(StreamEvent{Kind: EventThinkingDelta, Text: extra})
					}
				}
			case "text":
				s, _ := blk["text"].(string)
				if extra, ok := uniqueAppend(&p.text, s); ok {
					p.sawTextDelta = true
					if emit != nil {
						emit(StreamEvent{Kind: EventTextDelta, Text: extra})
					}
				}
			case "tool_use":
				st := p.upsertToolStep(blk["id"], blk["name"], blk["input"])
				if emit != nil {
					emit(StreamEvent{Kind: EventToolStart, Step: st})
				}
			}
		}
		p.sawThinkDelta = false
		p.sawTextDelta = false

	case "user":
		msg, _ := ev["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, rawBlk := range content {
			blk, _ := rawBlk.(map[string]any)
			if blk == nil || blk["type"] != "tool_result" {
				continue
			}
			id, _ := blk["tool_use_id"].(string)
			isErr, _ := blk["is_error"].(bool)
			out := extractClaudeToolResult(blk["content"])
			if idx, exists := p.stepIdx[id]; exists {
				p.steps[idx].Output = out
				p.steps[idx].IsError = isErr
				p.steps[idx].Done = true
				if emit != nil {
					emit(StreamEvent{Kind: EventToolEnd, Step: p.steps[idx]})
				}
			}
		}

	case "result":
		if isErr, _ := ev["is_error"].(bool); isErr {
			msg, _ := ev["result"].(string)
			if msg == "" {
				msg = "claude turn failed"
			}
			p.err = fmt.Errorf("%s", msg)
		}
		if p.text.Len() == 0 {
			if txt, _ := ev["result"].(string); txt != "" && p.err == nil {
				p.text.WriteString(txt)
			}
		}
	}
}

func (p *claudeStreamParser) upsertToolStep(idRaw, nameRaw, input any) model.ToolStep {
	if p.stepIdx == nil {
		p.stepIdx = make(map[string]int)
	}
	id, _ := idRaw.(string)
	name, _ := nameRaw.(string)
	name = normalizeToolName(name)
	if idx, exists := p.stepIdx[id]; exists {
		st := p.steps[idx]
		if name != "" {
			st.Name = name
		}
		if input != nil {
			st.Args = input
		}
		p.steps[idx] = st
		return st
	}
	st := model.ToolStep{ID: id, Name: name, Args: input}
	p.stepIdx[id] = len(p.steps)
	p.steps = append(p.steps, st)
	return st
}

// uniqueAppend writes s unless it is a replay of text already in buf.
// If s is a growing snapshot of buf, only the new suffix is written.
func uniqueAppend(buf *strings.Builder, s string) (string, bool) {
	if s == "" {
		return "", false
	}
	cur := buf.String()
	if cur == "" {
		buf.WriteString(s)
		return s, true
	}
	if strings.HasSuffix(cur, s) {
		return "", false
	}
	if strings.HasPrefix(s, cur) {
		s = s[len(cur):]
		if s == "" {
			return "", false
		}
	}
	buf.WriteString(s)
	return s, true
}

func extractClaudeToolResult(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		var parts []string
		for _, raw := range t {
			blk, _ := raw.(map[string]any)
			if blk == nil {
				continue
			}
			if txt, _ := blk["text"].(string); txt != "" {
				parts = append(parts, txt)
			} else if blk["type"] == "image" {
				parts = append(parts, "[screenshot]")
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}
