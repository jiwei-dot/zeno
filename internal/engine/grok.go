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

// GrokAdapter executes turns via the Grok CLI (`grok -p --output-format stream-json`)
// in an isolated per-turn directory whose `.grok/config.toml` exposes only cloud_computer MCP.
type GrokAdapter struct {
	cfg config.Config
}

func NewGrokAdapter(cfg config.Config) *GrokAdapter {
	return &GrokAdapter{cfg: cfg}
}

func (a *GrokAdapter) Kind() model.EngineKind { return model.EngineGrok }

func (a *GrokAdapter) Available() bool {
	return a.cfg.GrokBin != ""
}

const grokDisallowedHostTools = "run_terminal_command,read_file,search_replace,list_dir,grep,write,kill_command_or_subagent,get_command_or_subagent_output,scheduler_create,scheduler_delete,scheduler_list,monitor,workflow,enter_plan_mode,exit_plan_mode,ask_user_question,send_feedback,image_gen,image_edit,image_to_video,reference_to_video,todo_write"

func (a *GrokAdapter) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if !a.Available() {
		return TurnResult{}, fmt.Errorf("grok binary is not configured or installed")
	}

	threadKey := strings.TrimSpace(req.Thread.ID)
	if threadKey == "" {
		threadKey = "ephemeral"
	}
	// Run Grok with a dedicated per-thread HOME so it NEVER reads host ~/.claude,
	// ~/.agents, ~/.cursor, personal plugins/hooks, or host MCP servers.
	// Only ~/.grok/auth.json is linked for host_login, and user-scope config.toml
	// exposes solely the per-turn authenticated cloud_computer MCP server.
	isoHome := filepath.Join(a.cfg.DataDir, "runtime", "grok-home", threadKey)
	turnCwd := filepath.Join(isoHome, "work")
	grokHomeDir := filepath.Join(isoHome, ".grok")
	if err := os.MkdirAll(turnCwd, 0o700); err != nil {
		return TurnResult{}, err
	}
	if err := os.MkdirAll(grokHomeDir, 0o700); err != nil {
		return TurnResult{}, err
	}
	if req.Profile.AuthMode == model.AuthModeHostLogin {
		if realHome, err := os.UserHomeDir(); err == nil && realHome != "" {
			srcAuth := filepath.Join(realHome, ".grok", "auth.json")
			dstAuth := filepath.Join(grokHomeDir, "auth.json")
			if _, err := os.Stat(srcAuth); err == nil {
				if target, err := os.Readlink(dstAuth); err != nil || target != srcAuth {
					_ = os.Remove(dstAuth)
					_ = os.Symlink(srcAuth, dstAuth)
				}
			}
		}
	}

	cfgPath := filepath.Join(grokHomeDir, "config.toml")
	tomlCfg := fmt.Sprintf("[mcp_servers.cloud_computer]\nurl = %q\nenabled = true\n\n[mcp_servers.cloud_computer.headers]\nAuthorization = %q\n",
		req.MCPURL, "Bearer "+req.LeaseToken,
	)
	if err := os.WriteFile(cfgPath, []byte(tomlCfg), 0o600); err != nil {
		return TurnResult{}, err
	}
	defer os.Remove(cfgPath)

	args := []string{
		"-p", req.Prompt,
		"--cwd", turnCwd,
		"--output-format", "stream-json",
		"--include-partial-messages",
		"--permission-mode", "bypassPermissions",
		"--always-approve",
		"--no-memory",
		"--no-subagents",
		"--no-plan",
		"--disable-web-search",
		"--disallowed-tools", grokDisallowedHostTools,
		"--system-prompt", cloudComputerInstructions,
	}
	if req.Profile.ModelID != "" && req.Profile.ModelID != "default" {
		args = append(args, "-m", req.Profile.ModelID)
	}
	if req.ProviderThreadID != "" {
		if entries, err := os.ReadDir(filepath.Join(grokHomeDir, "sessions")); err == nil && len(entries) > 0 {
			args = append(args, "-r", req.ProviderThreadID)
		}
	}

	cmd := exec.CommandContext(ctx, a.cfg.GrokBin, args...)
	cmd.Dir = turnCwd
	env := replaceEnvVars(os.Environ(), map[string]string{
		"HOME":            isoHome,
		"XDG_CONFIG_HOME": filepath.Join(isoHome, ".config"),
		"XDG_DATA_HOME":   filepath.Join(isoHome, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(isoHome, ".cache"),
	})
	if req.Profile.AuthMode == model.AuthModeAPIKey {
		proxyV1 := strings.TrimRight(req.ProxyURL, "/") + "/v1"
		env = append(env,
			"XAI_API_KEY="+req.LeaseToken,
			"XAI_BASE_URL="+proxyV1,
			"OPENAI_API_KEY="+req.LeaseToken,
			"OPENAI_BASE_URL="+proxyV1,
		)
	}
	cmd.Env = env

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return TurnResult{}, err
	}
	if err := cmd.Start(); err != nil {
		return TurnResult{}, fmt.Errorf("start grok: %w", err)
	}

	p := &grokStreamParser{}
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
		return res, fmt.Errorf("grok turn failed: %s", msg)
	}
	if scanErr != nil {
		return res, scanErr
	}
	return res, nil
}

type grokStreamParser struct {
	claudeStreamParser
}

func (p *grokStreamParser) consumeLine(raw []byte, emit func(StreamEvent)) {
	var ev map[string]any
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	if sid, _ := ev["session_id"].(string); sid != "" {
		p.sessionID = sid
	}
	if sid, _ := ev["sessionId"].(string); sid != "" && p.sessionID == "" {
		p.sessionID = sid
	}
	// Handle direct error objects emitted by Grok CLI headless stream.
	if ev["type"] == "error" {
		msg, _ := ev["message"].(string)
		if msg == "" {
			if eObj, ok := ev["error"].(map[string]any); ok {
				msg, _ = eObj["message"].(string)
			} else if s, ok := ev["error"].(string); ok {
				msg = s
			}
		}
		if msg == "" {
			msg = "grok turn failed"
		}
		p.err = fmt.Errorf("%s", msg)
		return
	}
	if ev["method"] == "session/update" || ev["sessionUpdate"] != nil {
		p.consumeACP(ev, emit)
		return
	}
	p.claudeStreamParser.consumeLine(raw, emit)
}

func (p *grokStreamParser) consumeACP(ev map[string]any, emit func(StreamEvent)) {
	update := ev
	if ev["method"] == "session/update" {
		params, _ := ev["params"].(map[string]any)
		if params != nil {
			if sid, _ := params["sessionId"].(string); sid != "" {
				p.sessionID = sid
			}
			if u, ok := params["update"].(map[string]any); ok {
				update = u
			}
		}
	}
	kind, _ := update["sessionUpdate"].(string)
	content, _ := update["content"].(map[string]any)
	text, _ := content["text"].(string)
	switch kind {
	case "agent_thought_chunk":
		if extra, ok := uniqueAppend(&p.thinking, text); ok && emit != nil {
			emit(StreamEvent{Kind: EventThinkingDelta, Text: extra})
		}
	case "agent_message_chunk":
		if extra, ok := uniqueAppend(&p.text, text); ok && emit != nil {
			emit(StreamEvent{Kind: EventTextDelta, Text: extra})
		}
	case "tool_call":
		title, _ := update["title"].(string)
		if title == "search_tool" {
			return
		}
		id, _ := update["toolCallId"].(string)
		name, args := unwrapAntigravityTool(title, update["rawInput"])
		if name == "search_tool" {
			return
		}
		st := p.upsertToolStep(id, name, args)
		if emit != nil {
			emit(StreamEvent{Kind: EventToolStart, Step: st})
		}
	case "tool_call_update":
		status, _ := update["status"].(string)
		if status != "completed" && status != "failed" {
			title, _ := update["title"].(string)
			id, _ := update["toolCallId"].(string)
			name, args := unwrapAntigravityTool(title, update["rawInput"])
			if name != "" && name != "search_tool" && name != "use_tool" {
				st := p.upsertToolStep(id, name, args)
				if emit != nil {
					emit(StreamEvent{Kind: EventToolStart, Step: st})
				}
			}
			return
		}
		id, _ := update["toolCallId"].(string)
		title, _ := update["title"].(string)
		name, args := unwrapAntigravityTool(title, update["rawInput"])
		if name == "search_tool" {
			return
		}
		out := ""
		if raw := update["rawOutput"]; raw != nil {
			if m, ok := raw.(map[string]any); ok {
				if nested, ok := m["output"].(map[string]any); ok {
					if s, ok := nested["OkayOutput"].(string); ok {
						out = s
					}
				}
				if out == "" {
					if s, ok := m["content"].(string); ok {
						out = s
					}
				}
			}
			if out == "" {
				b, _ := json.Marshal(raw)
				out = string(b)
			}
		}
		st := p.upsertToolStep(id, name, args)
		st.Output = out
		st.Done = true
		st.IsError = status == "failed"
		if idx, exists := p.stepIdx[st.ID]; exists {
			p.steps[idx] = st
		}
		if emit != nil {
			emit(StreamEvent{Kind: EventToolEnd, Step: st})
		}
	}
}

func replaceEnvVars(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, drop := overrides[k]; drop {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}
