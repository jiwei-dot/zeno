package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/model"
)

func TestDesktopActionFastAndTextOnly(t *testing.T) {
	rec := &cmdLog{}
	srv := &guestServer{workspace: t.TempDir(), display: ":99", run: rec.run}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)

	start := time.Now()
	shot := postJSON(t, ts.URL+"/desktop/action", model.DesktopActionRequest{Action: "screenshot"})
	if shot.StatusCode != http.StatusOK {
		t.Fatalf("screenshot status %d: %s", shot.StatusCode, shot.Body)
	}
	var shotRes model.DesktopActionResult
	if err := json.Unmarshal(shot.Body, &shotRes); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(shotRes.ScreenshotB64)
	if err != nil || len(raw) < 8 || string(raw[:4]) != "\x89PNG" {
		t.Fatalf("screenshot did not return a PNG: %v len=%d", err, len(raw))
	}
	if !rec.saw("scrot") {
		t.Fatalf("screenshot should call scrot, calls=%v", rec.snapshot())
	}

	rec.reset()
	clickStarted := time.Now()
	click := postJSON(t, ts.URL+"/desktop/action", model.DesktopActionRequest{Action: "click", X: 40, Y: 50})
	if time.Since(clickStarted) > time.Second {
		t.Fatalf("click took too long: %s", time.Since(clickStarted))
	}
	if click.StatusCode != http.StatusOK {
		t.Fatalf("click status %d: %s", click.StatusCode, click.Body)
	}
	var clickRes model.DesktopActionResult
	if err := json.Unmarshal(click.Body, &clickRes); err != nil {
		t.Fatal(err)
	}
	if clickRes.ScreenshotB64 != "" {
		t.Fatal("click returned an image")
	}
	if clickRes.Message == "" {
		t.Fatal("click missing message")
	}
	joined := strings.Join(flatten(rec.snapshot()), " ")
	if strings.Contains(joined, "sleep") || strings.Contains(joined, "0.015") || strings.Contains(joined, "scrot") {
		t.Fatalf("click should be an instant xdotool action, calls=%s", joined)
	}
	if !strings.Contains(joined, "mousemove --sync 40 50 click 1") {
		t.Fatalf("unexpected click args: %s", joined)
	}

	rec.reset()
	keyStarted := time.Now()
	key := postJSON(t, ts.URL+"/desktop/action", model.DesktopActionRequest{Action: "key", Key: "Escape"})
	if time.Since(keyStarted) > time.Second {
		t.Fatalf("key took too long: %s", time.Since(keyStarted))
	}
	if key.StatusCode != http.StatusOK {
		t.Fatalf("key status %d: %s", key.StatusCode, key.Body)
	}
	var keyRes model.DesktopActionResult
	if err := json.Unmarshal(key.Body, &keyRes); err != nil {
		t.Fatal(err)
	}
	if keyRes.ScreenshotB64 != "" {
		t.Fatal("key returned an image")
	}
	if !strings.Contains(keyRes.Message, "Escape") {
		t.Fatalf("key message %q", keyRes.Message)
	}
	keyJoined := strings.Join(flatten(rec.snapshot()), " ")
	if strings.Contains(keyJoined, "scrot") || strings.Contains(keyJoined, "sleep") {
		t.Fatalf("key should not capture or sleep: %s", keyJoined)
	}
	if !strings.Contains(keyJoined, "key Escape") {
		t.Fatalf("expected Escape key, calls=%s", keyJoined)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("desktop actions too slow: %s", time.Since(start))
	}
}

func TestNormalizeX11Key(t *testing.T) {
	if got := normalizeX11Key("Enter"); got != "Return" {
		t.Fatalf("Enter -> %s", got)
	}
	if got := normalizeX11Key("Esc"); got != "Escape" {
		t.Fatalf("Esc -> %s", got)
	}
	if got := normalizeX11Key("ctrl+l"); got != "ctrl+l" {
		t.Fatalf("ctrl+l -> %s", got)
	}
}

func TestBrowserActionCDP(t *testing.T) {
	mock := newMockCDP(t)
	srv := &guestServer{workspace: t.TempDir(), display: ":99", cdpURL: mock.base}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)

	snap := postJSON(t, ts.URL+"/browser/action", model.BrowserActionRequest{Action: "snapshot"})
	if snap.StatusCode != http.StatusOK {
		t.Fatalf("snapshot status %d: %s", snap.StatusCode, snap.Body)
	}
	var snapRes model.BrowserActionResult
	if err := json.Unmarshal(snap.Body, &snapRes); err != nil {
		t.Fatal(err)
	}
	if snapRes.ScreenshotB64 != "" {
		t.Fatal("snapshot returned an image")
	}
	if !strings.Contains(snapRes.Snapshot, "[e1]") {
		t.Fatalf("snapshot missing refs: %s", snapRes.Snapshot)
	}

	click := postJSON(t, ts.URL+"/browser/action", model.BrowserActionRequest{Action: "click", Ref: "e1"})
	if click.StatusCode != http.StatusOK {
		t.Fatalf("click status %d: %s", click.StatusCode, click.Body)
	}
	var clickRes model.BrowserActionResult
	if err := json.Unmarshal(click.Body, &clickRes); err != nil {
		t.Fatal(err)
	}
	if clickRes.ScreenshotB64 != "" {
		t.Fatal("click returned an image")
	}
	if clickRes.Message == "" || clickRes.CursorX != 140 || clickRes.CursorY != 260 {
		t.Fatalf("click result %+v", clickRes)
	}
	if clickRes.TargetLabel != "Sign in" {
		t.Fatalf("label %q", clickRes.TargetLabel)
	}
	mice := mock.mice()
	if !sawMouse(mice, "mousePressed", 110, 220) || !sawMouse(mice, "mouseMoved", 110, 220) || !sawMouse(mice, "mouseReleased", 110, 220) {
		t.Fatalf("expected viewport click, got %+v", mice)
	}
	if sawOrigin(mice) {
		t.Fatal("dispatched a (0,0) click")
	}

	before := len(mock.mice())
	stale := postJSON(t, ts.URL+"/browser/action", model.BrowserActionRequest{Action: "click", Ref: "e9"})
	if stale.StatusCode != http.StatusBadRequest {
		t.Fatalf("stale status %d: %s", stale.StatusCode, stale.Body)
	}
	if !strings.Contains(string(stale.Body), "stale or unknown ref e9: call browser snapshot first") {
		t.Fatalf("stale body %s", stale.Body)
	}
	if len(mock.mice()) != before || sawOrigin(mock.mice()) {
		t.Fatalf("stale ref dispatched mouse events: %+v", mock.mice())
	}
}

type httpResult struct {
	StatusCode int
	Body       []byte
}

func postJSON(t *testing.T, url string, body any) httpResult {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return httpResult{StatusCode: resp.StatusCode, Body: buf}
}

type cmdLog struct {
	mu    sync.Mutex
	calls [][]string
}

func (c *cmdLog) run(_ context.Context, name string, args ...string) ([]byte, error) {
	c.mu.Lock()
	c.calls = append(c.calls, append([]string{name}, args...))
	c.mu.Unlock()
	if name == "scrot" && len(args) > 0 {
		f, err := os.Create(args[0])
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if err := png.Encode(f, image.NewNRGBA(image.Rect(0, 0, 2, 2))); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (c *cmdLog) reset() {
	c.mu.Lock()
	c.calls = nil
	c.mu.Unlock()
}

func (c *cmdLog) snapshot() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]string, len(c.calls))
	for i, call := range c.calls {
		out[i] = append([]string(nil), call...)
	}
	return out
}

func (c *cmdLog) saw(name string) bool {
	for _, call := range c.snapshot() {
		if len(call) > 0 && call[0] == name {
			return true
		}
	}
	return false
}

func flatten(calls [][]string) []string {
	out := make([]string, 0, len(calls))
	for _, call := range calls {
		out = append(out, strings.Join(call, " "))
	}
	return out
}

type mouseEvent struct {
	Type string
	X    float64
	Y    float64
}

type mockCDP struct {
	base string
	mu   sync.Mutex
	log  []mouseEvent
}

func newMockCDP(t *testing.T) *mockCDP {
	t.Helper()
	mock := &mockCDP{}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"Browser": "MockChrome"})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"id":                   "page1",
			"type":                 "page",
			"url":                  "https://example.com",
			"title":                "Example",
			"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/page/1",
		}})
	})
	mux.HandleFunc("/devtools/page/1", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			var msg struct {
				ID     int             `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			result := mock.handle(msg.Method, msg.Params)
			if err := conn.WriteJSON(map[string]any{"id": msg.ID, "result": result}); err != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mock.base = srv.URL
	return mock
}

func (m *mockCDP) handle(method string, params json.RawMessage) any {
	switch method {
	case "Runtime.evaluate":
		var body struct {
			Expression string `json:"expression"`
		}
		_ = json.Unmarshal(params, &body)
		return map[string]any{"result": map[string]any{"type": "object", "value": m.evalValue(body.Expression)}}
	case "Input.dispatchMouseEvent":
		var body struct {
			Type string  `json:"type"`
			X    float64 `json:"x"`
			Y    float64 `json:"y"`
		}
		_ = json.Unmarshal(params, &body)
		m.mu.Lock()
		m.log = append(m.log, mouseEvent{Type: body.Type, X: body.X, Y: body.Y})
		m.mu.Unlock()
		return map[string]any{}
	case "Page.navigate":
		return map[string]any{"frameId": "1"}
	default:
		return map[string]any{}
	}
}

func (m *mockCDP) evalValue(expr string) any {
	switch {
	case strings.Contains(expr, "__zenoSnapshot"):
		return map[string]any{
			"url":      "https://example.com",
			"title":    "Example",
			"snapshot": "URL: https://example.com\nTitle: Example\nText: hello\n[e1] button \"Sign in\"\n[e2] input[text] placeholder=\"Search\" value=\"\"",
		}
	case strings.Contains(expr, "__zenoResolve"):
		ref := extractRef(expr)
		if ref == "e1" {
			return map[string]any{"ok": true, "vx": 110, "vy": 220, "cursorX": 140, "cursorY": 260, "label": "Sign in"}
		}
		return map[string]any{"ok": false, "error": "stale or unknown ref " + ref + ": call browser snapshot first"}
	case strings.Contains(expr, "document.readyState"):
		return "complete"
	default:
		return true
	}
}

func (m *mockCDP) mice() []mouseEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]mouseEvent, len(m.log))
	copy(out, m.log)
	return out
}

func extractRef(expr string) string {
	const marker = `const ref = "`
	i := strings.Index(expr, marker)
	if i < 0 {
		return ""
	}
	rest := expr[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

func sawMouse(events []mouseEvent, kind string, x, y float64) bool {
	for _, ev := range events {
		if ev.Type == kind && ev.X == x && ev.Y == y {
			return true
		}
	}
	return false
}

func sawOrigin(events []mouseEvent) bool {
	for _, ev := range events {
		if ev.X == 0 && ev.Y == 0 {
			return true
		}
	}
	return false
}
