package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
)

const antigravityIdleTTL = 5 * time.Minute

type warmACP struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	rpc   *jsonRPCConn
	done  chan struct{}
}

// AntigravityAdapter drives `antigravity acp` via JSON-RPC 2.0 ACP over stdio,
// keeping a single warm worker alive briefly between turns and releasing it to 0 RAM when idle.
type AntigravityAdapter struct {
	cfg config.Config

	runMu     sync.Mutex
	mu        sync.Mutex
	warm      *warmACP
	idleTimer *time.Timer
}

func NewAntigravityAdapter(cfg config.Config) *AntigravityAdapter {
	return &AntigravityAdapter{cfg: cfg}
}

func (a *AntigravityAdapter) Kind() model.EngineKind { return model.EngineAntigravity }

func (a *AntigravityAdapter) Available() bool {
	return a.cfg.AntigravityBin != ""
}

func (a *AntigravityAdapter) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stopWarmLocked()
}

func (a *AntigravityAdapter) stopWarmLocked() {
	if a.idleTimer != nil {
		a.idleTimer.Stop()
		a.idleTimer = nil
	}
	if a.warm != nil {
		w := a.warm
		a.warm = nil
		_ = w.stdin.Close()
		if w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
	}
}

func (a *AntigravityAdapter) ensureWarm(ctx context.Context, cwd string) (*warmACP, error) {
	a.mu.Lock()
	if a.idleTimer != nil {
		a.idleTimer.Stop()
		a.idleTimer = nil
	}
	if a.warm != nil {
		select {
		case <-a.warm.done:
			a.warm = nil
		default:
			w := a.warm
			a.mu.Unlock()
			return w, nil
		}
	}
	a.mu.Unlock()

	args := []string{
		"acp",
		"--stdio",
		"--sandbox",
		"--include-default-customizations=false",
		"--app-data-dir", "antigravity-acp",
		"--cli_dir_name", "zeno",
	}
	if a.cfg.AntigravityDir != "" {
		args = append(args, "--gemini-dir", a.cfg.AntigravityDir)
	}

	cmd := exec.Command(a.cfg.AntigravityBin, args...)
	cmd.Dir = cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start antigravity acp: %w", err)
	}

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	rpc := newJSONRPCConn(stdin, stdout)
	go rpc.readLoop()

	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := rpc.call(initCtx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]any{"name": "zeno", "version": "2.0.0"},
	}); err != nil {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return nil, fmt.Errorf("antigravity initialize: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	w := &warmACP{cmd: cmd, stdin: stdin, rpc: rpc, done: done}
	a.mu.Lock()
	a.warm = w
	a.mu.Unlock()
	return w, nil
}

func (a *AntigravityAdapter) scheduleIdleReap() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.idleTimer != nil {
		a.idleTimer.Stop()
	}
	a.idleTimer = time.AfterFunc(antigravityIdleTTL, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.stopWarmLocked()
	})
}

func (a *AntigravityAdapter) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if !a.Available() {
		return TurnResult{}, fmt.Errorf("antigravity binary is not configured or installed")
	}

	// Serialize turns over the shared warm ACP stdio channel.
	a.runMu.Lock()
	defer a.runMu.Unlock()

	cwd := filepath.Join(a.cfg.DataDir, "runtime", "antigravity-empty")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return TurnResult{}, err
	}

	w, err := a.ensureWarm(ctx, cwd)
	if err != nil {
		return TurnResult{}, err
	}
	defer a.scheduleIdleReap()

	rpc := w.rpc
	// Discard history replay notifications emitted during session/load or session/set_model
	// so previous turns are never prepended to the new turn and never fill the channel buffer.
	rpc.discardEvents.Store(true)
	for len(rpc.events) > 0 {
		<-rpc.events
	}

	mcpServers := []map[string]any{
		{
			"type": "http",
			"name": "cloud_computer",
			"url":  req.MCPURL,
			"headers": []map[string]string{
				{"name": "Authorization", "value": "Bearer " + req.LeaseToken},
			},
		},
	}

	var availableModels []string
	sessionID := ""
	if req.ProviderThreadID != "" {
		loadResp, lErr := rpc.call(ctx, "session/load", map[string]any{
			"sessionId":  req.ProviderThreadID,
			"cwd":        cwd,
			"mcpServers": mcpServers,
		})
		if lErr == nil {
			var parsed struct {
				SessionID string `json:"sessionId"`
				Models    struct {
					Available []struct {
						ModelID string `json:"modelId"`
					} `json:"availableModels"`
				} `json:"models"`
			}
			_ = json.Unmarshal(loadResp, &parsed)
			for _, m := range parsed.Models.Available {
				availableModels = append(availableModels, m.ModelID)
			}
			if parsed.SessionID != "" {
				sessionID = parsed.SessionID
			} else {
				sessionID = req.ProviderThreadID
			}
		}
	}
	if sessionID == "" {
		newResp, nErr := rpc.call(ctx, "session/new", map[string]any{
			"cwd":        cwd,
			"mcpServers": mcpServers,
		})
		if nErr != nil {
			a.Close()
			return TurnResult{}, fmt.Errorf("antigravity session/new: %w", nErr)
		}
		var parsed struct {
			SessionID string `json:"sessionId"`
			Models    struct {
				Available []struct {
					ModelID string `json:"modelId"`
				} `json:"availableModels"`
			} `json:"models"`
		}
		if err := json.Unmarshal(newResp, &parsed); err != nil || parsed.SessionID == "" {
			return TurnResult{}, fmt.Errorf("antigravity session/new missing sessionId")
		}
		for _, m := range parsed.Models.Available {
			availableModels = append(availableModels, m.ModelID)
		}
		sessionID = parsed.SessionID
	}

	if targetModel := resolveAntigravityModel(req.Profile.ModelID, availableModels); targetModel != "" {
		_, _ = rpc.call(ctx, "session/set_model", map[string]any{
			"sessionId": sessionID,
			"modelId":   targetModel,
		})
	}

	// Drain any straggler setup updates, then enable live streaming for session/prompt.
	for len(rpc.events) > 0 {
		<-rpc.events
	}
	rpc.discardEvents.Store(false)
	defer rpc.discardEvents.Store(true)

	promptText := cloudComputerInstructions + "\n\n" + req.Prompt
	type promptOutcome struct {
		err error
	}
	promptDone := make(chan promptOutcome, 1)
	go func() {
		_, err := rpc.call(ctx, "session/prompt", map[string]any{
			"sessionId": sessionID,
			"prompt": []map[string]any{
				{"type": "text", "text": promptText},
			},
		})
		promptDone <- promptOutcome{err: err}
	}()

	var (
		textBuf  strings.Builder
		thinkBuf strings.Builder
		steps    []model.ToolStep
	)

	for {
		select {
		case <-ctx.Done():
			_ = rpc.notify("session/cancel", map[string]any{"sessionId": sessionID})
			return TurnResult{
				ProviderThreadID: sessionID,
				Text:             textBuf.String(),
				Thinking:         thinkBuf.String(),
				Steps:            steps,
			}, ctx.Err()

		case done := <-promptDone:
			for len(rpc.events) > 0 {
				msg := <-rpc.events
				a.handleNotification(msg, &textBuf, &thinkBuf, &steps, req.Emit)
			}
			return TurnResult{
				ProviderThreadID: sessionID,
				Text:             textBuf.String(),
				Thinking:         thinkBuf.String(),
				Steps:            steps,
			}, done.err

		case msg, ok := <-rpc.events:
			if !ok {
				a.Close()
				return TurnResult{
					ProviderThreadID: sessionID,
					Text:             textBuf.String(),
					Thinking:         thinkBuf.String(),
					Steps:            steps,
				}, fmt.Errorf("antigravity acp exited unexpectedly")
			}
			if msg.ID != nil {
				a.handlePermissionRequest(rpc, msg)
				continue
			}
			a.handleNotification(msg, &textBuf, &thinkBuf, &steps, req.Emit)
		}
	}
}

func (a *AntigravityAdapter) handlePermissionRequest(rpc *jsonRPCConn, msg rpcEnvelope) {
	if msg.Method != "session/request_permission" {
		_ = rpc.reply(msg.ID, map[string]any{})
		return
	}
	var p struct {
		ToolCall struct {
			Name  string `json:"name"`
			Title string `json:"title"`
			Kind  string `json:"kind"`
			Args  struct {
				ServerName string `json:"ServerName"`
				Server     string `json:"serverName"`
			} `json:"args"`
			RawInput struct {
				ServerName string `json:"ServerName"`
				Server     string `json:"serverName"`
			} `json:"rawInput"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(msg.Params, &p)
	allow := isAllowedAntigravityTool(p.ToolCall.Name, p.ToolCall.Args.ServerName, p.ToolCall.Args.Server, p.ToolCall.RawInput.ServerName, p.ToolCall.RawInput.Server)
	var chosen string
	for _, opt := range p.Options {
		if allow && strings.Contains(opt.Kind, "allow") {
			chosen = opt.OptionID
			break
		}
		if !allow && strings.Contains(opt.Kind, "reject") {
			chosen = opt.OptionID
			break
		}
	}
	if chosen == "" {
		_ = rpc.reply(msg.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
		return
	}
	_ = rpc.reply(msg.ID, map[string]any{
		"outcome": map[string]any{
			"outcome":  "selected",
			"optionId": chosen,
		},
	})
}

func isAllowedAntigravityTool(name string, serverNames ...string) bool {
	if name != "call_mcp_tool" {
		return false
	}
	for _, s := range serverNames {
		if s == "cloud_computer" {
			return true
		}
	}
	return false
}

func (a *AntigravityAdapter) handleNotification(
	msg rpcEnvelope,
	textBuf, thinkBuf *strings.Builder,
	steps *[]model.ToolStep,
	emit func(StreamEvent),
) {
	if msg.Method != "session/update" {
		return
	}
	var p struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			ToolCallID string `json:"toolCallId"`
			Title      string `json:"title"`
			Status     string `json:"status"`
			RawInput   any    `json:"rawInput"`
			RawOutput  any    `json:"rawOutput"`
		} `json:"update"`
	}
	if json.Unmarshal(msg.Params, &p) != nil {
		return
	}
	u := p.Update
	switch u.SessionUpdate {
	case "agent_thought_chunk":
		if u.Content.Text != "" {
			thinkBuf.WriteString(u.Content.Text)
			if emit != nil {
				emit(StreamEvent{Kind: EventThinkingDelta, Text: u.Content.Text})
			}
		}
	case "agent_message_chunk":
		if u.Content.Text != "" {
			textBuf.WriteString(u.Content.Text)
			if emit != nil {
				emit(StreamEvent{Kind: EventTextDelta, Text: u.Content.Text})
			}
		}
	case "tool_call":
		name, args := unwrapAntigravityTool(u.Title, u.RawInput)
		st := model.ToolStep{
			ID:   u.ToolCallID,
			Name: name,
			Args: args,
		}
		if emit != nil {
			emit(StreamEvent{Kind: EventToolStart, Step: st})
		}
	case "tool_call_update":
		if u.Status == "completed" || u.Status == "failed" {
			out := ""
			if u.RawOutput != nil {
				b, _ := json.Marshal(u.RawOutput)
				out = string(b)
			}
			name, args := unwrapAntigravityTool(u.Title, u.RawInput)
			st := model.ToolStep{
				ID:      u.ToolCallID,
				Name:    name,
				Args:    args,
				Output:  out,
				IsError: u.Status == "failed",
				Done:    true,
			}
			*steps = append(*steps, st)
			if emit != nil {
				emit(StreamEvent{Kind: EventToolEnd, Step: st})
			}
		}
	}
}

// unwrapAntigravityTool lifts the real MCP tool out of a call_mcp_tool envelope.
// Antigravity reports every cloud-computer call as title "call_mcp_tool" with the
// actual name and arguments nested in rawInput.
func unwrapAntigravityTool(title string, rawInput any) (string, any) {
	name := title
	args := rawInput
	toolName := ""
	var inner any
	hasInner := false
	if m, ok := rawInput.(map[string]any); ok {
		for _, key := range []string{"ToolName", "toolName", "tool_name"} {
			if s, ok := m[key].(string); ok && s != "" {
				toolName = s
				break
			}
		}
		if v, ok := m["Arguments"]; ok {
			inner, hasInner = v, true
		} else if v, ok := m["arguments"]; ok {
			inner, hasInner = v, true
		} else if v, ok := m["tool_input"]; ok {
			inner, hasInner = v, true
		}
	}
	if title == "call_mcp_tool" || title == "use_tool" || (toolName != "" && hasInner) {
		if toolName != "" {
			name = toolName
		}
		if hasInner {
			args = inner
		}
	}
	return normalizeToolName(name), args
}

func resolveAntigravityModel(requested string, available []string) string {
	req := strings.TrimSpace(requested)
	if req == "" || req == "default" {
		return ""
	}
	if len(available) == 0 {
		return req
	}
	for _, m := range available {
		if m == req {
			return m
		}
	}
	// If the admin entered a base model name (e.g. "gemini-4-hydrogen"), prefer its "-high" variant.
	for _, suffix := range []string{"-high", "-medium", "-low"} {
		cand := req + suffix
		for _, m := range available {
			if m == cand {
				return m
			}
		}
	}
	prefix := req + "-"
	for _, m := range available {
		if strings.HasPrefix(m, prefix) {
			return m
		}
	}
	return req
}
