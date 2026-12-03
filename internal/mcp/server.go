package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"image/png"
	"net/http"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/agentcred"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/scheduler"
)

// Server exposes cloud-computer tools over JSON-RPC 2.0 MCP (Streamable HTTP)
// and transparently wakes suspended user sandboxes before forwarding calls.
type Server struct {
	sched *scheduler.Scheduler
	drv   driver.SandboxDriver
	bus   *events.Bus
	creds *agentcred.Store
}

// NewServer creates a host-side MCP gateway bound to the scheduler and driver.
func NewServer(sched *scheduler.Scheduler, drv driver.SandboxDriver, bus *events.Bus) *Server {
	return &Server{
		sched: sched,
		drv:   drv,
		bus:   bus,
		creds: agentcred.New(),
	}
}

// SetCreds shares the credential store with the model proxy.
func (s *Server) SetCreds(creds *agentcred.Store) {
	if creds != nil {
		s.creds = creds
	}
}

// Issue binds a container credential to one user and one tenant.
func (s *Server) Issue(userID, tenantID string) (string, error) {
	return s.creds.Issue(userID, tenantID)
}

// Revoke drops a container credential.
func (s *Server) Revoke(token string) {
	s.creds.Revoke(token)
}

// Creds returns the store shared with the model proxy.
func (s *Server) Creds() *agentcred.Store {
	return s.creds
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

// ServeHTTP handles POST /mcp JSON-RPC requests.
// The user comes only from a container credential. Query, header, and argument user ids are ignored.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST /mcp required for JSON-RPC", http.StatusMethodNotAllowed)
		return
	}
	id, ok := s.creds.Lookup(bearerToken(r))
	if !ok || id.UserID == "" {
		http.Error(w, "credential required", http.StatusUnauthorized)
		return
	}
	userID := id.UserID

	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeRPC(w, http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "invalid JSON: " + err.Error()},
		})
		return
	}

	switch req.Method {
	case "initialize":
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities": map[string]any{
					"tools": map[string]any{"listChanged": false},
				},
				"serverInfo": map[string]any{
					"name":    "zeno-desktop",
					"version": "0.1.0",
				},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		})
	case "tools/list":
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolDefinitions()},
		})
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeRPC(w, http.StatusBadRequest, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params: " + err.Error()},
			})
			return
		}
		res, err := s.ExecuteTool(r.Context(), userID, params.Name, params.Arguments)
		if err != nil {
			writeRPC(w, http.StatusOK, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{
						{"type": "text", "text": redact.Text(err.Error())},
					},
				},
			})
			return
		}
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		})
	default:
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		})
	}
}

// ExecuteTool acquires the user's sandbox (waking from snapshot if suspended),
// dispatches the tool call, broadcasts live events to watchers, and releases exec lock.
func (s *Server) ExecuteTool(ctx context.Context, userID, name string, args map[string]any) (map[string]any, error) {
	if userID == "" {
		return nil, fmt.Errorf("credential required")
	}

	s.emit(model.Event{
		Timestamp: time.Now(),
		UserID:    userID,
		Type:      "tool_start",
		Tool:      name,
		Message:   fmt.Sprintf("running %s", name),
		Data:      args,
	})

	sb, err := s.sched.AcquireForExec(ctx, userID)
	if err != nil {
		s.emit(model.Event{
			Timestamp: time.Now(),
			UserID:    userID,
			Type:      "tool_result",
			Tool:      name,
			Message:   "error: " + err.Error(),
		})
		return nil, err
	}
	defer s.sched.ReleaseExec(userID)

	switch name {
	case "bash_exec":
		cmd := strArg(args, "cmd")
		workdir := strArg(args, "workdir")
		timeoutSec := intArg(args, "timeout_sec")
		res, err := s.drv.Exec(ctx, sb, model.ExecRequest{
			Cmd:        cmd,
			Workdir:    workdir,
			TimeoutSec: timeoutSec,
		})
		if err != nil {
			return nil, err
		}
		s.emit(model.Event{
			Timestamp: time.Now(),
			UserID:    userID,
			Type:      "tool_output",
			Tool:      name,
			Message:   fmt.Sprintf("$ %s (exit=%d, %dms)", cmd, res.ExitCode, res.DurationMs),
			Data:      res,
		})
		outText := fmt.Sprintf("exit_code: %d\nstdout:\n%s", res.ExitCode, res.Stdout)
		if res.Stderr != "" {
			outText += "\nstderr:\n" + res.Stderr
		}
		return textResult(outText), nil

	case "file_read":
		res, err := s.drv.ReadFile(ctx, sb, model.FileReadRequest{
			Path:      strArg(args, "path"),
			StartLine: intArg(args, "start_line"),
			EndLine:   intArg(args, "end_line"),
		})
		if err != nil {
			return nil, err
		}
		s.emit(model.Event{
			Timestamp: time.Now(),
			UserID:    userID,
			Type:      "tool_result",
			Tool:      name,
			Message:   fmt.Sprintf("read %s (%d lines)", res.Path, res.Lines),
		})
		return textResult(res.Content), nil

	case "file_write":
		path := strArg(args, "path")
		content := strArg(args, "content")
		if err := s.drv.WriteFile(ctx, sb, model.FileWriteRequest{
			Path:    path,
			Content: content,
		}); err != nil {
			return nil, err
		}
		s.emit(model.Event{
			Timestamp: time.Now(),
			UserID:    userID,
			Type:      "tool_result",
			Tool:      name,
			Message:   fmt.Sprintf("wrote %s (%d bytes)", path, len(content)),
		})
		return textResult("wrote " + path), nil

	case "file_list":
		entries, err := s.drv.ListFiles(ctx, sb, strArg(args, "path"))
		if err != nil {
			return nil, err
		}
		raw, _ := json.MarshalIndent(entries, "", "  ")
		s.emit(model.Event{
			Timestamp: time.Now(),
			UserID:    userID,
			Type:      "tool_result",
			Tool:      name,
			Message:   fmt.Sprintf("listed %d entries", len(entries)),
		})
		return textResult(string(raw)), nil

	case "browser_open", "browser_move", "browser_click", "browser_double_click", "browser_right_click", "browser_drag", "browser_scroll", "browser_type", "browser_key", "browser_screenshot":
		action := name[len("browser_"):]
		req := model.BrowserActionRequest{
			Action: action,
			URL:    strArg(args, "url"),
			X:      intArg(args, "x"),
			Y:      intArg(args, "y"),
			ToX:    intArg(args, "to_x"),
			ToY:    intArg(args, "to_y"),
			DeltaX: intArg(args, "delta_x"),
			DeltaY: intArg(args, "delta_y"),
			Text:   strArg(args, "text"),
			Key:    strArg(args, "key"),
		}

		// Broadcast immediate cursor/action telemetry so frontend virtual cursor glides in real time.
		if action != "screenshot" {
			s.emit(model.Event{
				Timestamp: time.Now(),
				UserID:    userID,
				Type:      "cursor_action",
				Tool:      name,
				Message:   action,
				Data:      req,
			})
		}

		res, err := s.drv.BrowserAction(ctx, sb, req)
		if err != nil {
			return nil, err
		}
		shotB64, shotMime := compressScreenshotToJPEG(res.ScreenshotB64, 72)
		if shotB64 != "" {
			s.emit(model.Event{
				Timestamp: time.Now(),
				UserID:    userID,
				Type:      "screenshot",
				Tool:      name,
				Message:   res.Message,
				Data: map[string]any{
					"image_b64": shotB64,
					"mime_type": shotMime,
					"url":       res.URL,
					"action":    action,
					"x":         req.X,
					"y":         req.Y,
					"to_x":      req.ToX,
					"to_y":      req.ToY,
					"delta_y":   req.DeltaY,
				},
			})
		}
		content := []map[string]any{
			{"type": "text", "text": fmt.Sprintf("%s (url=%s)", res.Message, res.URL)},
		}
		if shotB64 != "" {
			content = append(content, map[string]any{
				"type":     "image",
				"data":     shotB64,
				"mimeType": shotMime,
			})
		}
		return map[string]any{"content": content}, nil

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "bash_exec",
			"description": "Execute a shell command inside the user's isolated cloud computer workspace.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cmd":         map[string]any{"type": "string", "description": "Shell command to run"},
					"workdir":     map[string]any{"type": "string", "description": "Optional relative working directory"},
					"timeout_sec": map[string]any{"type": "integer", "description": "Timeout in seconds"},
				},
				"required": []string{"cmd"},
			},
		},
		{
			"name":        "file_read",
			"description": "Read a file inside the user's cloud computer workspace.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string"},
					"start_line": map[string]any{"type": "integer"},
					"end_line":   map[string]any{"type": "integer"},
				},
				"required": []string{"path"},
			},
		},
		{
			"name":        "file_write",
			"description": "Write or overwrite a file inside the user's cloud computer workspace.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"path", "content"},
			},
		},
		{
			"name":        "file_list",
			"description": "List files and directories inside the user's cloud computer workspace.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "browser_open",
			"description": "Open a URL in the cloud computer Google Chrome browser (1280x800 display) and return a screenshot.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url": map[string]any{"type": "string"},
				},
				"required": []string{"url"},
			},
		},
		{
			"name":        "browser_move",
			"description": "Smoothly move the mouse cursor to (x, y) on the 1280x800 desktop.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x": map[string]any{"type": "integer"},
					"y": map[string]any{"type": "integer"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "browser_click",
			"description": "Smoothly move to (x, y) on the 1280x800 display and left-click.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x": map[string]any{"type": "integer"},
					"y": map[string]any{"type": "integer"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "browser_double_click",
			"description": "Smoothly move to (x, y) and double-click.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x": map[string]any{"type": "integer"},
					"y": map[string]any{"type": "integer"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "browser_right_click",
			"description": "Smoothly move to (x, y) and right-click.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x": map[string]any{"type": "integer"},
					"y": map[string]any{"type": "integer"},
				},
				"required": []string{"x", "y"},
			},
		},
		{
			"name":        "browser_drag",
			"description": "Drag mouse from (x, y) to (to_x, to_y) on the 1280x800 display.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":    map[string]any{"type": "integer"},
					"y":    map[string]any{"type": "integer"},
					"to_x": map[string]any{"type": "integer"},
					"to_y": map[string]any{"type": "integer"},
				},
				"required": []string{"x", "y", "to_x", "to_y"},
			},
		},
		{
			"name":        "browser_scroll",
			"description": "Scroll the page or scrollable pane at optional (x, y). Positive delta_y scrolls down, negative scrolls up.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"x":       map[string]any{"type": "integer", "description": "Optional x coordinate on 1280x800 display"},
					"y":       map[string]any{"type": "integer", "description": "Optional y coordinate on 1280x800 display"},
					"delta_x": map[string]any{"type": "integer", "description": "Horizontal scroll pixels (+ right, - left)"},
					"delta_y": map[string]any{"type": "integer", "description": "Vertical scroll pixels (+ down, - up, e.g. 400)"},
				},
			},
		},
		{
			"name":        "browser_type",
			"description": "Type text and optionally press a key (e.g. Return) into the focused element.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text": map[string]any{"type": "string"},
					"key":  map[string]any{"type": "string"},
				},
			},
		},
		{
			"name":        "browser_key",
			"description": "Press a key or hotkey combination (e.g. Return, Tab, Escape, Page_Down, ctrl+l, ctrl+c).",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key": map[string]any{"type": "string"},
				},
				"required": []string{"key"},
			},
		},
		{
			"name":        "browser_screenshot",
			"description": "Capture the current 1280x800 cloud computer screen. Avoid calling this right after browser_open/click/type/scroll because those actions already return the latest screenshot.",
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
	}
}

func (s *Server) emit(ev model.Event) {
	if s.bus == nil {
		return
	}
	ev.Message = redact.Text(ev.Message)
	ev.Data = redact.Value(ev.Data)
	s.bus.Publish(ev)
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

func strArg(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func intArg(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func textResult(s string) map[string]any {
	return map[string]any{
		"content": []map[string]any{
			{"type": "text", "text": s},
		},
	}
}

func writeRPC(w http.ResponseWriter, status int, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

func compressScreenshotToJPEG(rawB64 string, quality int) (string, string) {
	if rawB64 == "" {
		return "", ""
	}
	rawBytes, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return rawB64, "image/png"
	}
	img, err := png.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		return rawB64, "image/png"
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return rawB64, "image/png"
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), "image/jpeg"
}
