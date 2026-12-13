package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/lease"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/sandbox"
	"github.com/jiwei/agent-sandbox/internal/store"
)

type stubRuntime struct{}

func (stubRuntime) Inspect(context.Context, string) (sandbox.ContainerStatus, error) {
	return sandbox.ContainerStatus{Exists: true, State: model.StateRunning, AgentPort: 18100, VNCPort: 5910}, nil
}
func (stubRuntime) CreateAndStart(context.Context, string, string, string) (int, int, error) {
	return 18100, 5910, nil
}
func (stubRuntime) StartExisting(context.Context, string) (int, int, error) { return 18100, 5910, nil }
func (stubRuntime) Pause(context.Context, string) error                     { return nil }
func (stubRuntime) Unpause(context.Context, string) error                   { return nil }
func (stubRuntime) Stop(context.Context, string) error                      { return nil }
func (stubRuntime) Remove(context.Context, string) error                    { return nil }
func (stubRuntime) WaitReady(context.Context, string) error                 { return nil }
func (stubRuntime) SyncTime(context.Context, string) error                  { return nil }
func (stubRuntime) Exec(_ context.Context, _ string, req model.ExecRequest) (*model.ExecResult, error) {
	return &model.ExecResult{Stdout: "ran: " + req.Cmd, ExitCode: 0, DurationMs: 5}, nil
}
func (stubRuntime) ReadFile(context.Context, string, model.FileReadRequest) (*model.FileReadResult, error) {
	return &model.FileReadResult{Content: "hello"}, nil
}
func (stubRuntime) WriteFile(context.Context, string, model.FileWriteRequest) error { return nil }
func (stubRuntime) ListFiles(context.Context, string, string) ([]model.FileEntry, error) {
	return nil, nil
}
func (stubRuntime) BrowserAction(_ context.Context, _ string, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	switch req.Action {
	case "snapshot":
		return &model.BrowserActionResult{OK: true, Message: "snapshot", Snapshot: "[e1] button \"Sign in\""}, nil
	case "click":
		return &model.BrowserActionResult{OK: true, Message: "clicked", CursorX: 120, CursorY: 80, TargetLabel: "Sign in"}, nil
	default:
		return &model.BrowserActionResult{OK: true, Message: req.Action}, nil
	}
}
func (stubRuntime) DesktopAction(_ context.Context, _ string, req model.DesktopActionRequest) (*model.DesktopActionResult, error) {
	if req.Action == "screenshot" {
		var buf bytes.Buffer
		_ = png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1)))
		return &model.DesktopActionResult{OK: true, Message: "captured", ScreenshotB64: base64.StdEncoding.EncodeToString(buf.Bytes())}, nil
	}
	return &model.DesktopActionResult{OK: true, Message: "clicked " + req.Action}, nil
}
func (stubRuntime) Screenshot(context.Context, string) ([]byte, error) { return []byte("raw"), nil }

func TestMCPAuthAndToolExecution(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u := model.User{ID: "u1", Email: "alice@example.com", Username: "alice", Role: "admin", CreatedAt: time.Now()}
	if err := st.CreateUser(u, "hash"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	cfg := config.Default()
	cfg.DataDir = dir
	bus := events.NewBus()
	sbMgr := sandbox.NewManager(cfg, st, stubRuntime{}, bus)
	leases := lease.NewStore()
	srv := NewServer(st, leases, sbMgr, bus)

	// Unauthenticated request rejected even with ?user=alice.
	req := httptest.NewRequest(http.MethodPost, "/mcp?user=alice", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	tok, err := leases.Issue(lease.Identity{UserID: u.ID, ThreadID: "th1", ProfileID: "p1"})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	// Authenticated tools/call with secret token redacts leaked sk- values.
	body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bash_exec","arguments":{"cmd":"echo sk-1234567890abcdef"}}}`
	req2 := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
	req2.Header.Set("Authorization", "Bearer "+tok)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec2.Code, rec2.Body.String())
	}
	var rpcResp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &rpcResp); err != nil {
		t.Fatalf("decode rpc: %v", err)
	}
	if len(rpcResp.Result.Content) == 0 || bytes.Contains([]byte(rpcResp.Result.Content[0].Text), []byte("sk-1234567890abcdef")) {
		t.Fatalf("expected redacted tool output, got %+v", rpcResp)
	}
}

func TestMCPSixToolsCursorAndImages(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u := model.User{ID: "u1", Email: "alice@example.com", Username: "alice", Role: "admin", CreatedAt: time.Now()}
	if err := st.CreateUser(u, "hash"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	cfg := config.Default()
	cfg.DataDir = dir
	bus := events.NewBus()
	sbMgr := sandbox.NewManager(cfg, st, stubRuntime{}, bus)
	leases := lease.NewStore()
	srv := NewServer(st, leases, sbMgr, bus)
	tok, err := leases.Issue(lease.Identity{UserID: u.ID, ThreadID: "th1", ProfileID: "p1"})
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	list := callMCP(t, srv, tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var listed struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(list, &listed); err != nil {
		t.Fatal(err)
	}
	want := []string{"bash_exec", "file_read", "file_write", "file_list", "browser", "desktop"}
	if len(listed.Result.Tools) != len(want) {
		t.Fatalf("expected %d tools, got %+v", len(want), listed.Result.Tools)
	}
	for i, name := range want {
		if listed.Result.Tools[i].Name != name {
			t.Fatalf("tool[%d]=%s, want %s", i, listed.Result.Tools[i].Name, name)
		}
	}

	ch, cancel := bus.Subscribe(u.ID)
	defer cancel()

	snap := callMCP(t, srv, tok, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser","arguments":{"action":"snapshot"}}}`)
	assertTextOnly(t, snap, "[e1]")
	ev := waitEvent(t, ch)
	if ev.Type != "cursor_action" || payloadString(ev.Payload, "action") != "activity" || payloadString(ev.Payload, "label") != "读取页面元素" {
		t.Fatalf("snapshot cursor event %+v", ev.Payload)
	}

	click := callMCP(t, srv, tok, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"browser","arguments":{"action":"click","ref":"e1"}}}`)
	assertTextOnly(t, click, "clicked")
	ev = waitEvent(t, ch)
	if payloadString(ev.Payload, "action") != "click" || payloadNumber(ev.Payload, "x") != 120 || payloadNumber(ev.Payload, "y") != 80 {
		t.Fatalf("click cursor event %+v", ev.Payload)
	}

	desk := callMCP(t, srv, tok, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"desktop","arguments":{"action":"click","x":10,"y":12}}}`)
	assertTextOnly(t, desk, "clicked")
	ev = waitEvent(t, ch)
	if payloadString(ev.Payload, "action") != "click" {
		t.Fatalf("desktop cursor event %+v", ev.Payload)
	}

	imageCall := callMCP(t, srv, tok, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"desktop","arguments":{"action":"screenshot"}}}`)
	if !contentHasType(t, imageCall, "image") {
		t.Fatalf("desktop screenshot should return an image: %s", imageCall)
	}
}

func callMCP(t *testing.T, srv *Server, token, body string) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func assertTextOnly(t *testing.T, raw []byte, needle string) {
	t.Helper()
	items := contentItems(t, raw)
	if contentHasType(t, raw, "image") {
		t.Fatalf("expected text only, got %s", raw)
	}
	found := false
	for _, item := range items {
		if item.Type == "text" && bytes.Contains([]byte(item.Text), []byte(needle)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("text %q not in %s", needle, raw)
	}
}

type rpcContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func contentItems(t *testing.T, raw []byte) []rpcContent {
	t.Helper()
	var resp struct {
		Result struct {
			Content []rpcContent `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		t.Fatal(err)
	}
	return resp.Result.Content
}

func contentHasType(t *testing.T, raw []byte, kind string) bool {
	t.Helper()
	for _, item := range contentItems(t, raw) {
		if item.Type == kind {
			return true
		}
	}
	return false
}

func waitEvent(t *testing.T, ch <-chan events.Event) events.Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for cursor event")
	}
	return events.Event{}
}

func payloadString(payload any, key string) string {
	record, _ := payload.(map[string]any)
	s, _ := record[key].(string)
	return s
}

func payloadNumber(payload any, key string) int {
	record, _ := payload.(map[string]any)
	switch n := record[key].(type) {
	case int:
		return n
	case float64:
		return int(n)
	default:
		return 0
	}
}
