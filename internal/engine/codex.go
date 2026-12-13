package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
)

// CodexAdapter executes turns via `codex app-server` JSON-RPC 2.0 over stdio.
type CodexAdapter struct {
	cfg config.Config
}

func NewCodexAdapter(cfg config.Config) *CodexAdapter {
	return &CodexAdapter{cfg: cfg}
}

func (a *CodexAdapter) Kind() model.EngineKind { return model.EngineCodex }

func (a *CodexAdapter) Available() bool {
	return a.cfg.CodexBin != ""
}

func (a *CodexAdapter) RunTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if !a.Available() {
		return TurnResult{}, fmt.Errorf("codex binary is not configured or installed")
	}

	threadKey := strings.TrimSpace(req.Thread.ID)
	if threadKey == "" {
		threadKey = "ephemeral"
	}
	// Run Codex with an isolated HOME & CODEX_HOME and disable ALL host built-in
	// execution/file/browser/plugin features so Codex can ONLY call cloud_computer MCP.
	isoHome := filepath.Join(a.cfg.DataDir, "runtime", "codex-home", threadKey)
	cwd := filepath.Join(isoHome, "work")
	codexHome := filepath.Join(isoHome, ".codex")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		return TurnResult{}, err
	}
	if err := os.MkdirAll(codexHome, 0o700); err != nil {
		return TurnResult{}, err
	}
	if req.Profile.AuthMode == model.AuthModeHostLogin {
		if realHome, err := os.UserHomeDir(); err == nil && realHome != "" {
			srcAuth := filepath.Join(realHome, ".codex", "auth.json")
			dstAuth := filepath.Join(codexHome, "auth.json")
			if _, err := os.Stat(srcAuth); err == nil {
				if target, err := os.Readlink(dstAuth); err != nil || target != srcAuth {
					_ = os.Remove(dstAuth)
					_ = os.Symlink(srcAuth, dstAuth)
				}
			}
		}
	}

	args := []string{
		"app-server",
		"--disable", "shell_tool",
		"--disable", "unified_exec",
		"--disable", "view_image",
		"--disable", "image_generation",
		"--disable", "browser_use",
		"--disable", "computer_use",
		"--disable", "in_app_browser",
		"--disable", "in_app_local_automation",
		"--disable", "code_mode_host",
		"--disable", "plugins",
		"--disable", "apps",
		"--disable", "hooks",
		"--disable", "multi_agent",
	}
	cmd := exec.Command(a.cfg.CodexBin, args...)
	cmd.Dir = cwd
	env := replaceEnvVars(os.Environ(), map[string]string{
		"HOME":            isoHome,
		"CODEX_HOME":      codexHome,
		"XDG_CONFIG_HOME": filepath.Join(isoHome, ".config"),
		"XDG_DATA_HOME":   filepath.Join(isoHome, ".local", "share"),
		"XDG_CACHE_HOME":  filepath.Join(isoHome, ".cache"),
		"ZENO_MCP_TOKEN":  req.LeaseToken,
	})
	if req.Profile.AuthMode == model.AuthModeAPIKey {
		env = append(env,
			"ZENO_PROXY_TOKEN="+req.LeaseToken,
			"OPENAI_API_KEY="+req.LeaseToken,
			"OPENAI_BASE_URL="+strings.TrimRight(req.ProxyURL, "/")+"/v1",
		)
	}
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return TurnResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return TurnResult{}, err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return TurnResult{}, fmt.Errorf("start codex app-server: %w", err)
	}
	defer func() {
		_ = stdin.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()

	rpc := newJSONRPCConn(stdin, stdout)
	go rpc.readLoop()

	if _, err := rpc.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]any{"name": "zeno", "version": "2.0.0"},
	}); err != nil {
		return TurnResult{}, fmt.Errorf("codex initialize: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	_ = rpc.notify("initialized", nil)

	cfgOverrides := map[string]any{
		"mcp_servers": map[string]any{
			"cloud_computer": map[string]any{
				"url":                  req.MCPURL,
				"bearer_token_env_var": "ZENO_MCP_TOKEN",
			},
		},
	}
	modelProvider := ""
	if req.Profile.AuthMode == model.AuthModeAPIKey {
		modelProvider = "zeno_proxy"
		cfgOverrides["model_providers"] = map[string]any{
			"zeno_proxy": map[string]any{
				"name":     "Zeno Proxy",
				"base_url": strings.TrimRight(req.ProxyURL, "/") + "/v1",
				"env_key":  "ZENO_PROXY_TOKEN",
				"wire_api": "chat",
			},
		}
	}

	baseParams := map[string]any{
		"cwd":                   cwd,
		"approvalPolicy":        "untrusted",
		"sandbox":               "read-only",
		"developerInstructions": cloudComputerInstructions,
		"config":                cfgOverrides,
	}
	if req.Profile.ModelID != "" && req.Profile.ModelID != "default" {
		baseParams["model"] = req.Profile.ModelID
	}
	if modelProvider != "" {
		baseParams["modelProvider"] = modelProvider
	}

	var threadResp json.RawMessage
	if req.ProviderThreadID != "" {
		resumeParams := cloneMap(baseParams)
		resumeParams["threadId"] = req.ProviderThreadID
		threadResp, err = rpc.call(ctx, "thread/resume", resumeParams)
	}
	if req.ProviderThreadID == "" || err != nil {
		startParams := cloneMap(baseParams)
		startParams["ephemeral"] = false
		threadResp, err = rpc.call(ctx, "thread/start", startParams)
		if err != nil {
			return TurnResult{}, fmt.Errorf("codex thread/start: %w (%s)", err, strings.TrimSpace(stderr.String()))
		}
	}

	var tParsed struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(threadResp, &tParsed); err != nil || tParsed.Thread.ID == "" {
		return TurnResult{}, fmt.Errorf("codex thread id missing")
	}
	codexThreadID := tParsed.Thread.ID

	turnParams := map[string]any{
		"threadId":       codexThreadID,
		"cwd":            cwd,
		"approvalPolicy": "untrusted",
		"input": []map[string]any{
			{"type": "text", "text": req.Prompt},
		},
	}
	if req.Profile.ModelID != "" && req.Profile.ModelID != "default" {
		turnParams["model"] = req.Profile.ModelID
	}
	turnResp, err := rpc.call(ctx, "turn/start", turnParams)
	if err != nil {
		return TurnResult{ProviderThreadID: codexThreadID}, fmt.Errorf("codex turn/start: %w", err)
	}
	var turnParsed struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	_ = json.Unmarshal(turnResp, &turnParsed)

	var (
		textBuf  strings.Builder
		thinkBuf strings.Builder
		steps    []model.ToolStep
	)

	for {
		select {
		case <-ctx.Done():
			if turnParsed.Turn.ID != "" {
				_, _ = rpc.call(context.Background(), "turn/interrupt", map[string]any{
					"threadId": codexThreadID,
					"turnId":   turnParsed.Turn.ID,
				})
			}
			return TurnResult{
				ProviderThreadID: codexThreadID,
				Text:             textBuf.String(),
				Thinking:         thinkBuf.String(),
				Steps:            steps,
			}, ctx.Err()

		case msg, ok := <-rpc.events:
			if !ok {
				return TurnResult{
					ProviderThreadID: codexThreadID,
					Text:             textBuf.String(),
					Thinking:         thinkBuf.String(),
					Steps:            steps,
				}, fmt.Errorf("codex app-server exited unexpectedly: %s", strings.TrimSpace(stderr.String()))
			}

			if msg.ID != nil {
				switch msg.Method {
				case "item/commandExecution/requestApproval",
					"item/fileChange/requestApproval",
					"execCommandApproval",
					"applyPatchApproval":
					_ = rpc.reply(msg.ID, map[string]any{"decision": "decline"})
				case "mcpServer/elicitation/request":
					_ = rpc.reply(msg.ID, map[string]any{"action": "decline"})
				default:
					_ = rpc.reply(msg.ID, map[string]any{})
				}
				continue
			}

			switch msg.Method {
			case "item/agentMessage/delta":
				var p struct {
					Delta string `json:"delta"`
				}
				if json.Unmarshal(msg.Params, &p) == nil && p.Delta != "" {
					textBuf.WriteString(p.Delta)
					if req.Emit != nil {
						req.Emit(StreamEvent{Kind: EventTextDelta, Text: p.Delta})
					}
				}
			case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
				var p struct {
					Delta string `json:"delta"`
				}
				if json.Unmarshal(msg.Params, &p) == nil && p.Delta != "" {
					thinkBuf.WriteString(p.Delta)
					if req.Emit != nil {
						req.Emit(StreamEvent{Kind: EventThinkingDelta, Text: p.Delta})
					}
				}
			case "item/started":
				var p struct {
					Item struct {
						ID        string `json:"id"`
						Type      string `json:"type"`
						Tool      string `json:"tool"`
						Arguments any    `json:"arguments"`
					} `json:"item"`
				}
				if json.Unmarshal(msg.Params, &p) == nil {
					if p.Item.Type == "reasoning" && req.Emit != nil {
						req.Emit(StreamEvent{Kind: EventPhase, Text: "thinking"})
					}
					if p.Item.Type == "mcpToolCall" {
						st := model.ToolStep{ID: p.Item.ID, Name: normalizeToolName(p.Item.Tool), Args: p.Item.Arguments}
						if req.Emit != nil {
							req.Emit(StreamEvent{Kind: EventToolStart, Step: st})
						}
					}
				}
			case "item/completed":
				var p struct {
					Item struct {
						ID        string         `json:"id"`
						Type      string         `json:"type"`
						Tool      string         `json:"tool"`
						Arguments any            `json:"arguments"`
						Status    string         `json:"status"`
						Error     map[string]any `json:"error"`
						Result    struct {
							Content []map[string]any `json:"content"`
						} `json:"result"`
					} `json:"item"`
				}
				if json.Unmarshal(msg.Params, &p) == nil && p.Item.Type == "mcpToolCall" {
					outText, isErr := extractMCPResult(p.Item.Result.Content, p.Item.Error, p.Item.Status)
					st := model.ToolStep{
						ID:      p.Item.ID,
						Name:    normalizeToolName(p.Item.Tool),
						Args:    p.Item.Arguments,
						Output:  outText,
						IsError: isErr,
						Done:    true,
					}
					steps = append(steps, st)
					if req.Emit != nil {
						req.Emit(StreamEvent{Kind: EventToolEnd, Step: st})
					}
				}
			case "turn/completed":
				var p struct {
					Turn struct {
						Status string `json:"status"`
						Error  *struct {
							Message string `json:"message"`
						} `json:"error"`
					} `json:"turn"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				var turnErr error
				if p.Turn.Status == "failed" {
					msg := "codex turn failed"
					if p.Turn.Error != nil && p.Turn.Error.Message != "" {
						msg = p.Turn.Error.Message
					}
					turnErr = fmt.Errorf("%s", msg)
				}
				return TurnResult{
					ProviderThreadID: codexThreadID,
					Text:             textBuf.String(),
					Thinking:         thinkBuf.String(),
					Steps:            steps,
				}, turnErr
			}
		}
	}
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func extractMCPResult(content []map[string]any, errObj map[string]any, status string) (string, bool) {
	if errObj != nil {
		if m, _ := errObj["message"].(string); m != "" {
			return m, true
		}
	}
	var parts []string
	for _, blk := range content {
		if t, _ := blk["text"].(string); t != "" {
			parts = append(parts, t)
		} else if blk["type"] == "image" {
			parts = append(parts, "[screenshot]")
		}
	}
	return strings.Join(parts, "\n"), status == "failed"
}

// --- Minimal JSON-RPC 2.0 stdio transport shared by Codex & Antigravity ---

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type jsonRPCConn struct {
	w             io.Writer
	r             io.Reader
	wmu           sync.Mutex
	pmu           sync.Mutex
	nextID        atomic.Int64
	discardEvents atomic.Bool
	pend          map[string]chan rpcEnvelope
	events        chan rpcEnvelope
}

func newJSONRPCConn(w io.Writer, r io.Reader) *jsonRPCConn {
	return &jsonRPCConn{
		w:      w,
		r:      r,
		pend:   make(map[string]chan rpcEnvelope),
		events: make(chan rpcEnvelope, 128),
	}
}

func (c *jsonRPCConn) readLoop() {
	defer close(c.events)
	sc := bufio.NewScanner(c.r)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var msg rpcEnvelope
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		if len(msg.ID) > 0 && msg.Method == "" {
			key := string(msg.ID)
			c.pmu.Lock()
			ch := c.pend[key]
			delete(c.pend, key)
			c.pmu.Unlock()
			if ch != nil {
				ch <- msg
				close(ch)
			}
			continue
		}
		if c.discardEvents.Load() && len(msg.ID) == 0 {
			continue
		}
		c.events <- msg
	}
}

func (c *jsonRPCConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	idNum := c.nextID.Add(1)
	idRaw, _ := json.Marshal(idNum)
	key := string(idRaw)

	ch := make(chan rpcEnvelope, 1)
	c.pmu.Lock()
	c.pend[key] = ch
	c.pmu.Unlock()

	if err := c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      idNum,
		"method":  method,
		"params":  params,
	}); err != nil {
		c.pmu.Lock()
		delete(c.pend, key)
		c.pmu.Unlock()
		return nil, err
	}

	select {
	case <-ctx.Done():
		c.pmu.Lock()
		delete(c.pend, key)
		c.pmu.Unlock()
		return nil, ctx.Err()
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("connection closed")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("rpc error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

func (c *jsonRPCConn) notify(method string, params any) error {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		payload["params"] = params
	}
	return c.writeJSON(payload)
}

func (c *jsonRPCConn) reply(id json.RawMessage, result any) error {
	var idVal any
	_ = json.Unmarshal(id, &idVal)
	return c.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      idVal,
		"result":  result,
	})
}

func (c *jsonRPCConn) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}
