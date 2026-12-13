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
	"path/filepath"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/sandbox"
	"github.com/jiwei/agent-sandbox/internal/store"
)

// Server exposes cloud-computer tools over JSON-RPC 2.0 Streamable HTTP MCP.
// Caller identity is derived strictly from the lease Bearer token.
type Server struct {
	st     *store.Store
	leases *lease.Store
	sb     *sandbox.Manager
	bus    *events.Bus
}

func NewServer(st *store.Store, leases *lease.Store, sb *sandbox.Manager, bus *events.Bus) *Server {
	return &Server{st: st, leases: leases, sb: sb, bus: bus}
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

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST /mcp required", http.StatusMethodNotAllowed)
		return
	}
	id, ok := s.leases.Lookup(bearerToken(r))
	if !ok || id.UserID == "" {
		http.Error(w, "credential required", http.StatusUnauthorized)
		return
	}
	user, err := s.st.GetUserByID(id.UserID)
	if err != nil {
		http.Error(w, "credential required", http.StatusUnauthorized)
		return
	}

	var req rpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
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
				"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
				"serverInfo":      map[string]any{"name": "zeno-cloud-computer", "version": "2.0.0"},
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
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
				Error:   &rpcError{Code: -32602, Message: "invalid params"},
			})
			return
		}
		res, err := s.executeTool(r.Context(), user, id.ThreadID, params.Name, params.Arguments)
		if err != nil {
			writeRPC(w, http.StatusOK, rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": redact.Text(err.Error())}},
				},
			})
			return
		}
		writeRPC(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: res})
	default:
		writeRPC(w, http.StatusOK, rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found: " + req.Method},
		})
	}
}

func (s *Server) executeTool(ctx context.Context, user model.User, threadID, name string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	switch name {
	case "bash_exec":
		s.publishCursor(user.ID, threadID, map[string]any{"action": "activity", "label": "运行命令"})
		res, err := s.sb.Exec(ctx, user, model.ExecRequest{
			Cmd:        strArg(args, "cmd"),
			Workdir:    strArg(args, "workdir"),
			TimeoutSec: intArg(args, "timeout_sec"),
		})
		if err != nil {
			return nil, err
		}
		txt := fmt.Sprintf("exit_code: %d\nduration_ms: %d\nstdout:\n%s\nstderr:\n%s",
			res.ExitCode, res.DurationMs, redact.Text(res.Stdout), redact.Text(res.Stderr))
		return textResult(txt, res.ExitCode != 0), nil

	case "file_read":
		path := strArg(args, "path")
		s.publishCursor(user.ID, threadID, map[string]any{"action": "activity", "label": fileActivity("读取", path)})
		res, err := s.sb.ReadFile(ctx, user, model.FileReadRequest{
			Path:      path,
			StartLine: intArg(args, "start_line"),
			EndLine:   intArg(args, "end_line"),
		})
		if err != nil {
			return nil, err
		}
		return textResult(redact.Text(res.Content), false), nil

	case "file_write":
		path := strArg(args, "path")
		s.publishCursor(user.ID, threadID, map[string]any{"action": "activity", "label": fileActivity("写入", path)})
		err := s.sb.WriteFile(ctx, user, model.FileWriteRequest{
			Path:    path,
			Content: strArg(args, "content"),
		})
		if err != nil {
			return nil, err
		}
		return textResult("ok", false), nil

	case "file_list":
		s.publishCursor(user.ID, threadID, map[string]any{"action": "activity", "label": "列出目录"})
		entries, err := s.sb.ListFiles(ctx, user, strArg(args, "path"))
		if err != nil {
			return nil, err
		}
		b, _ := json.MarshalIndent(entries, "", "  ")
		return textResult(string(b), false), nil

	case "browser":
		req := model.BrowserActionRequest{
			Action: strArg(args, "action"),
			URL:    strArg(args, "url"),
			Ref:    strArg(args, "ref"),
			Text:   strArg(args, "text"),
			Clear:  boolArg(args, "clear"),
			Key:    strArg(args, "key"),
			DeltaX: intArg(args, "delta_x"),
			DeltaY: intArg(args, "delta_y"),
		}
		res, err := s.sb.BrowserAction(ctx, user, req)
		if err != nil {
			return nil, err
		}
		s.emitBrowserCursor(user.ID, threadID, req, res)
		if res.ScreenshotB64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(res.ScreenshotB64)
			if decErr == nil {
				return imageResult(raw, redact.Text(res.Message)), nil
			}
		}
		return textResult(redact.Text(browserText(res)), !res.OK), nil

	case "desktop":
		req := model.DesktopActionRequest{
			Action: strArg(args, "action"),
			X:      intArg(args, "x"),
			Y:      intArg(args, "y"),
			ToX:    intArg(args, "to_x"),
			ToY:    intArg(args, "to_y"),
			DeltaX: intArg(args, "delta_x"),
			DeltaY: intArg(args, "delta_y"),
			Text:   strArg(args, "text"),
			Key:    strArg(args, "key"),
		}
		s.publishCursor(user.ID, threadID, desktopCursorPayload(req))
		res, err := s.sb.DesktopAction(ctx, user, req)
		if err != nil {
			return nil, err
		}
		if res.ScreenshotB64 != "" {
			raw, decErr := base64.StdEncoding.DecodeString(res.ScreenshotB64)
			if decErr == nil {
				return imageResult(raw, redact.Text(res.Message)), nil
			}
		}
		return textResult(redact.Text(res.Message), !res.OK), nil

	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (s *Server) emitBrowserCursor(userID, threadID string, req model.BrowserActionRequest, res *model.BrowserActionResult) {
	if res.CursorX > 0 || res.CursorY > 0 {
		s.publishCursor(userID, threadID, map[string]any{
			"action": req.Action,
			"x":      res.CursorX,
			"y":      res.CursorY,
			"label":  res.TargetLabel,
		})
		return
	}
	switch req.Action {
	case "open", "press", "scroll", "snapshot":
		s.publishCursor(userID, threadID, map[string]any{
			"action": "activity",
			"label":  browserActivityLabel(req),
		})
	}
}

func (s *Server) publishCursor(userID, threadID string, payload map[string]any) {
	if s.bus == nil {
		return
	}
	s.bus.Publish(events.Event{
		Type:     "cursor_action",
		UserID:   userID,
		ThreadID: threadID,
		Payload:  payload,
	})
}

func browserActivityLabel(req model.BrowserActionRequest) string {
	switch req.Action {
	case "open":
		return "打开网页"
	case "snapshot":
		return "读取页面元素"
	case "press":
		if key := strings.TrimSpace(req.Key); key != "" {
			return "按键 " + key
		}
		return "按键"
	case "scroll":
		return "滚动"
	default:
		return req.Action
	}
}

func browserText(res *model.BrowserActionResult) string {
	parts := make([]string, 0, 2)
	if msg := strings.TrimSpace(res.Message); msg != "" {
		parts = append(parts, msg)
	}
	if snap := strings.TrimSpace(res.Snapshot); snap != "" {
		parts = append(parts, snap)
	}
	if len(parts) == 0 {
		return "ok"
	}
	return strings.Join(parts, "\n")
}

func desktopCursorPayload(req model.DesktopActionRequest) map[string]any {
	switch req.Action {
	case "click", "double_click", "right_click", "drag", "scroll":
		payload := map[string]any{
			"action": req.Action,
			"x":      req.X,
			"y":      req.Y,
			"to_x":   req.ToX,
			"to_y":   req.ToY,
		}
		if label := desktopActionLabel(req); label != "" {
			payload["label"] = label
		}
		return payload
	case "type", "key":
		payload := map[string]any{"action": req.Action}
		if label := desktopActionLabel(req); label != "" {
			payload["label"] = label
		}
		return payload
	default:
		return map[string]any{"action": "activity", "label": "截图"}
	}
}

func desktopActionLabel(req model.DesktopActionRequest) string {
	switch req.Action {
	case "type":
		return clipRunes(req.Text, 24)
	case "key":
		return strings.TrimSpace(req.Key)
	default:
		return ""
	}
}

func fileActivity(prefix, path string) string {
	base := filepath.Base(strings.TrimSpace(path))
	if base == "." || base == string(filepath.Separator) || base == "" {
		return prefix
	}
	return prefix + " " + base
}

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

func textResult(text string, isErr bool) map[string]any {
	return map[string]any{
		"isError": isErr,
		"content": []map[string]any{{"type": "text", "text": text}},
	}
}

func imageResult(pngBytes []byte, note string) map[string]any {
	data, mimeType := compressScreenshot(pngBytes)
	content := []map[string]any{}
	if note != "" {
		content = append(content, map[string]any{"type": "text", "text": note})
	}
	content = append(content, map[string]any{
		"type":     "image",
		"data":     base64.StdEncoding.EncodeToString(data),
		"mimeType": mimeType,
	})
	return map[string]any{
		"isError": false,
		"content": content,
	}
}

func compressScreenshot(raw []byte) ([]byte, string) {
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return raw, "image/png"
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 78}); err != nil {
		return raw, "image/png"
	}
	if out.Len() < len(raw) {
		return out.Bytes(), "image/jpeg"
	}
	return raw, "image/png"
}

func strArg(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func intArg(m map[string]any, key string) int {
	switch n := m[key].(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func boolArg(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

func bearerToken(r *http.Request) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func writeRPC(w http.ResponseWriter, status int, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		toolDef("bash_exec", "Run a shell command inside the user's cloud computer (/workspace).", map[string]any{
			"cmd":         prop("string", "Shell command to execute."),
			"workdir":     prop("string", "Optional working directory."),
			"timeout_sec": prop("integer", "Optional timeout in seconds (default 30)."),
		}, "cmd"),
		toolDef("file_read", "Read a text file inside the user's cloud computer.", map[string]any{
			"path":       prop("string", "Path inside /workspace."),
			"start_line": prop("integer", "Optional 1-based start line."),
			"end_line":   prop("integer", "Optional 1-based end line."),
		}, "path"),
		toolDef("file_write", "Write a text file inside the user's cloud computer.", map[string]any{
			"path":    prop("string", "Path inside /workspace."),
			"content": prop("string", "Full file content."),
		}, "path", "content"),
		toolDef("file_list", "List files in a directory inside the user's cloud computer.", map[string]any{
			"path": prop("string", "Directory path (default /workspace)."),
		}),
		toolDef("browser", "Automate Chrome by element ref. Prefer open, then snapshot, then click/type/press. screenshot only when pixels are required.", map[string]any{
			"action":  enumProp("Browser action.", "open", "snapshot", "click", "type", "press", "scroll", "screenshot"),
			"url":     prop("string", "URL for open."),
			"ref":     prop("string", "Element ref from the latest snapshot, such as e1."),
			"text":    prop("string", "Text to insert."),
			"clear":   map[string]any{"type": "boolean", "description": "Select all and delete existing text before typing."},
			"key":     prop("string", "Key or chord, such as Enter or Control+a."),
			"delta_x": prop("integer", "Horizontal scroll delta."),
			"delta_y": prop("integer", "Vertical scroll delta."),
		}, "action"),
		toolDef("desktop", "Instant X11 fallback for native apps and canvases. screenshot only when visual inspection is required.", map[string]any{
			"action":  enumProp("Desktop action.", "click", "double_click", "right_click", "drag", "type", "key", "scroll", "screenshot"),
			"x":       prop("integer", "X coordinate on the 1280x800 desktop."),
			"y":       prop("integer", "Y coordinate on the 1280x800 desktop."),
			"to_x":    prop("integer", "Drag end X."),
			"to_y":    prop("integer", "Drag end Y."),
			"delta_x": prop("integer", "Horizontal scroll delta."),
			"delta_y": prop("integer", "Vertical scroll delta."),
			"text":    prop("string", "Text to type."),
			"key":     prop("string", "Key or chord, such as Return or ctrl+l."),
		}, "action"),
	}
}

func toolDef(name, desc string, props map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        name,
		"description": desc,
		"inputSchema": schema,
	}
}

func prop(typ, desc string) map[string]any {
	return map[string]any{"type": typ, "description": desc}
}

func enumProp(desc string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": desc, "enum": values}
}
