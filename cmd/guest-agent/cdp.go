package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/model"
)

const chromeFlags = "--no-sandbox --test-type --disable-infobars --disable-dev-shm-usage --disable-gpu --no-first-run --no-default-browser-check --disable-features=Translate --start-maximized --user-data-dir=/workspace/.chrome --remote-debugging-port=9222"

const snapshotJS = `(() => {
  /*__zenoSnapshot*/
  const MAX = 180;
  const sel = 'a[href],button,input:not([type="hidden"]),textarea,select,[role="button"],[role="link"],[role="textbox"],[role="checkbox"],[role="radio"],[role="combobox"],[role="tab"],[role="menuitem"],[role="switch"],[contenteditable="true"],[contenteditable=""],[onclick],[tabindex]';
  function clip(s, n) {
    s = String(s == null ? "" : s).replace(/\s+/g, " ").trim();
    return s.length > n ? s.slice(0, n) + "…" : s;
  }
  function visible(el) {
    if (!el || !el.isConnected) return false;
    const r = el.getBoundingClientRect();
    if (r.width < 1 || r.height < 1) return false;
    const st = getComputedStyle(el);
    if (st.visibility === "hidden" || st.display === "none" || Number(st.opacity) === 0) return false;
    if (el.getAttribute("aria-hidden") === "true") return false;
    if (r.bottom <= 0 || r.right <= 0 || r.top >= window.innerHeight || r.left >= window.innerWidth) return false;
    return true;
  }
  function describe(el, ref) {
    const tag = el.tagName.toLowerCase();
    const role = el.getAttribute("role");
    let kind = role || tag;
    if (tag === "input") kind = "input[" + (el.getAttribute("type") || "text") + "]";
    const text = clip(el.getAttribute("aria-label") || el.innerText || "", 80);
    let line = "[" + ref + "] " + kind;
    if (text) line += ' "' + text.replace(/"/g, "'") + '"';
    const ph = el.getAttribute("placeholder");
    if (ph) line += ' placeholder="' + clip(ph, 60).replace(/"/g, "'") + '"';
    if (tag === "input" || tag === "textarea") line += ' value="' + clip(el.value || "", 60).replace(/"/g, "'") + '"';
    return line;
  }
  const nodes = [];
  const seen = new Set();
  for (const el of document.querySelectorAll(sel)) {
    if (nodes.length >= MAX) break;
    if (seen.has(el) || el.disabled || el.getAttribute("aria-disabled") === "true") continue;
    if (!visible(el)) continue;
    seen.add(el);
    nodes.push(el);
  }
  const gen = ((window.__zenoRefs && window.__zenoRefs.gen) || 0) + 1;
  const map = {};
  const lines = [];
  nodes.forEach((el, i) => {
    const ref = "e" + (i + 1);
    map[ref] = el;
    lines.push(describe(el, ref));
  });
  window.__zenoRefs = { gen: gen, map: map };
  const summary = clip((document.body && document.body.innerText) || "", 500);
  const snapshot = ["URL: " + location.href, "Title: " + document.title, "Text: " + summary].concat(lines).join("\n");
  return { url: location.href, title: document.title, snapshot: snapshot };
})()`

func resolveExpr(ref string) string {
	return `(() => {
  /*__zenoResolve*/
  const ref = ` + strconv.Quote(ref) + `;
  const bag = window.__zenoRefs;
  const el = bag && bag.map ? bag.map[ref] : null;
  const fail = { ok: false, error: "stale or unknown ref " + ref + ": call browser snapshot first" };
  if (!el || !el.isConnected) return fail;
  const st = getComputedStyle(el);
  const r0 = el.getBoundingClientRect();
  if (r0.width < 1 || r0.height < 1 || st.visibility === "hidden" || st.display === "none") return fail;
  el.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" });
  try { el.focus(); } catch (e) {}
  const r = el.getBoundingClientRect();
  const vx = r.left + r.width / 2;
  const vy = r.top + r.height / 2;
  const clamp = (n, max) => Math.max(0, Math.min(max, Math.round(n)));
  const cursorX = clamp(window.screenX + vx, 1280);
  const cursorY = clamp(window.screenY + (window.outerHeight - window.innerHeight) + vy, 800);
  const raw = el.getAttribute("aria-label") || el.getAttribute("placeholder") || el.innerText || el.value || el.tagName || "";
  const label = String(raw).replace(/\s+/g, " ").trim().slice(0, 80);
  return { ok: true, vx: vx, vy: vy, cursorX: cursorX, cursorY: cursorY, label: label };
})()`
}

func scrollExpr(dx, dy int) string {
	return fmt.Sprintf("/*__zenoScroll*/ window.scrollBy(%d,%d); true", dx, dy)
}

func staleRefError(ref string) string {
	return fmt.Sprintf("stale or unknown ref %s: call browser snapshot first", ref)
}

func (s *guestServer) handleBrowserAction(w http.ResponseWriter, r *http.Request) {
	var req model.BrowserActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	switch req.Action {
	case "open":
		if strings.TrimSpace(req.URL) == "" {
			http.Error(w, "url required", http.StatusBadRequest)
			return
		}
		if err := s.ensureChrome(ctx); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := s.browser().navigate(ctx, req.URL); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		snap, err := s.browser().snapshot(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if snap.URL == "" {
			snap.URL = req.URL
		}
		writeBrowser(w, model.BrowserActionResult{
			Message:  "opened " + req.URL,
			URL:      snap.URL,
			Title:    snap.Title,
			Snapshot: snap.Snapshot,
		})
	case "snapshot":
		snap, err := s.browser().snapshot(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeBrowser(w, model.BrowserActionResult{
			Message:  "captured snapshot",
			URL:      snap.URL,
			Title:    snap.Title,
			Snapshot: snap.Snapshot,
		})
	case "click":
		geom, ok := s.resolveOrWrite(w, ctx, req.Ref)
		if !ok {
			return
		}
		if err := s.browser().click(ctx, geom.VX, geom.VY); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeBrowser(w, model.BrowserActionResult{
			Message:     "clicked " + req.Ref,
			CursorX:     int(geom.CursorX),
			CursorY:     int(geom.CursorY),
			TargetLabel: geom.Label,
		})
	case "type":
		var geom *resolved
		if strings.TrimSpace(req.Ref) != "" {
			g, ok := s.resolveOrWrite(w, ctx, req.Ref)
			if !ok {
				return
			}
			geom = &g
			if err := s.browser().click(ctx, g.VX, g.VY); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if req.Clear {
			if err := s.browser().pressChord(ctx, "Control+a"); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if err := s.browser().pressChord(ctx, "Backspace"); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if req.Text != "" {
			if err := s.browser().insertText(ctx, req.Text); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if req.Key != "" {
			if err := s.browser().pressChord(ctx, req.Key); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		out := model.BrowserActionResult{Message: "typed input"}
		if geom != nil {
			out.CursorX = int(geom.CursorX)
			out.CursorY = int(geom.CursorY)
			out.TargetLabel = geom.Label
		}
		writeBrowser(w, out)
	case "press":
		if strings.TrimSpace(req.Key) == "" {
			http.Error(w, "key required", http.StatusBadRequest)
			return
		}
		if err := s.browser().pressChord(ctx, req.Key); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeBrowser(w, model.BrowserActionResult{Message: "pressed key " + req.Key})
	case "scroll":
		var geom *resolved
		if strings.TrimSpace(req.Ref) != "" {
			g, ok := s.resolveOrWrite(w, ctx, req.Ref)
			if !ok {
				return
			}
			geom = &g
		}
		dx, dy := req.DeltaX, req.DeltaY
		if strings.TrimSpace(req.Ref) == "" && dx == 0 && dy == 0 {
			dy = 480
		}
		if dx != 0 || dy != 0 {
			if _, err := s.browser().eval(ctx, scrollExpr(dx, dy)); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		out := model.BrowserActionResult{Message: fmt.Sprintf("scrolled (dx=%d, dy=%d)", dx, dy)}
		if geom != nil {
			out.CursorX = int(geom.CursorX)
			out.CursorY = int(geom.CursorY)
			out.TargetLabel = geom.Label
		}
		writeBrowser(w, out)
	case "screenshot":
		b64, err := s.browserScreenshot(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeBrowser(w, model.BrowserActionResult{Message: "captured screenshot", ScreenshotB64: b64})
	default:
		http.Error(w, "unsupported action: "+req.Action, http.StatusBadRequest)
	}
}

func (s *guestServer) resolveOrWrite(w http.ResponseWriter, ctx context.Context, ref string) (resolved, bool) {
	if strings.TrimSpace(ref) == "" {
		http.Error(w, staleRefError(ref), http.StatusBadRequest)
		return resolved{}, false
	}
	geom, err := s.browser().resolve(ctx, ref)
	if err != nil {
		status := http.StatusInternalServerError
		if strings.Contains(err.Error(), "stale or unknown ref") {
			status = http.StatusBadRequest
		}
		http.Error(w, err.Error(), status)
		return resolved{}, false
	}
	return geom, true
}

func writeBrowser(w http.ResponseWriter, res model.BrowserActionResult) {
	res.OK = true
	writeJSON(w, http.StatusOK, res)
}

func (s *guestServer) ensureChrome(ctx context.Context) error {
	if s.browser().alive(ctx) {
		return nil
	}
	bin := findBrowserBin()
	if bin == "" {
		return errors.New("no chromium/chrome binary found")
	}
	_, _ = s.exec(ctx, "bash", "-lc", "rm -f /workspace/.chrome/Singleton* /home/ubuntu/.config/google-chrome/Singleton*")
	if err := os.MkdirAll("/workspace/.chrome", 0o755); err != nil {
		return err
	}
	script := fmt.Sprintf("nohup %s %s >/tmp/chrome.log 2>&1 &", strconv.Quote(bin), chromeFlags)
	if out, err := s.exec(ctx, "bash", "-lc", script); err != nil {
		return fmt.Errorf("start chrome: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return s.browser().waitAlive(ctx, 8*time.Second)
}

func (s *guestServer) browserScreenshot(ctx context.Context) (string, error) {
	if s.browser().alive(ctx) {
		if b64, err := s.browser().capturePNG(ctx); err == nil && b64 != "" {
			return b64, nil
		}
	}
	pngBytes, err := s.captureDisplayPNG(ctx)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(pngBytes), nil
}

func (s *guestServer) browser() *cdpManager {
	s.cdpOnce.Do(func() {
		base := s.cdpURL
		if base == "" {
			base = "http://127.0.0.1:9222"
		}
		s.cdp = newCDPManager(base)
	})
	return s.cdp
}

type pageSnap struct {
	URL      string `json:"url"`
	Title    string `json:"title"`
	Snapshot string `json:"snapshot"`
}

type resolved struct {
	OK      bool    `json:"ok"`
	Error   string  `json:"error"`
	VX      float64 `json:"vx"`
	VY      float64 `json:"vy"`
	CursorX float64 `json:"cursorX"`
	CursorY float64 `json:"cursorY"`
	Label   string  `json:"label"`
}

type cdpReply struct {
	Result json.RawMessage
	Err    error
}

type cdpIncoming struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type cdpTarget struct {
	Type                 string `json:"type"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

type cdpManager struct {
	baseURL string
	http    *http.Client

	connectMu sync.Mutex
	mu        sync.Mutex
	writeMu   sync.Mutex
	conn      *websocket.Conn
	nextID    int
	pending   map[int]chan cdpReply
	loadCh    chan struct{}
}

func newCDPManager(base string) *cdpManager {
	return &cdpManager{
		baseURL: strings.TrimRight(base, "/"),
		http:    &http.Client{Timeout: 2 * time.Second},
		pending: make(map[int]chan cdpReply),
		loadCh:  make(chan struct{}, 4),
	}
}

func (m *cdpManager) alive(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/json/version", nil)
	if err != nil {
		return false
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

func (m *cdpManager) waitAlive(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if m.alive(ctx) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("chrome debugging port 9222 not ready")
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *cdpManager) ensureConn(ctx context.Context) error {
	m.mu.Lock()
	if m.conn != nil {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	m.mu.Lock()
	if m.conn != nil {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	wsURL, err := m.pageWebSocket(ctx)
	if err != nil {
		return err
	}
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	conn, _, err := dialer.DialContext(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("cdp dial: %w", err)
	}

	m.mu.Lock()
	m.conn = conn
	if m.pending == nil {
		m.pending = make(map[int]chan cdpReply)
	}
	m.mu.Unlock()
	go m.readLoop(conn)
	return nil
}

func (m *cdpManager) pageWebSocket(ctx context.Context) (string, error) {
	var targets []cdpTarget
	if err := m.getJSON(ctx, http.MethodGet, "/json/list", &targets); err != nil {
		return "", err
	}
	for _, target := range targets {
		if target.Type == "page" && target.WebSocketDebuggerURL != "" {
			return target.WebSocketDebuggerURL, nil
		}
	}
	var created cdpTarget
	err := m.getJSON(ctx, http.MethodPut, "/json/new?about:blank", &created)
	if err != nil || created.WebSocketDebuggerURL == "" {
		if err2 := m.getJSON(ctx, http.MethodGet, "/json/new?about:blank", &created); err2 != nil && created.WebSocketDebuggerURL == "" {
			if err != nil {
				return "", err
			}
			return "", err2
		}
	}
	if created.WebSocketDebuggerURL == "" {
		return "", errors.New("cdp created page without websocket url")
	}
	return created.WebSocketDebuggerURL, nil
}

func (m *cdpManager) getJSON(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, m.baseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("cdp %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (m *cdpManager) readLoop(conn *websocket.Conn) {
	defer func() {
		m.mu.Lock()
		if m.conn == conn {
			m.conn = nil
		}
		for id, ch := range m.pending {
			select {
			case ch <- cdpReply{Err: errors.New("cdp connection closed")}:
			default:
			}
			delete(m.pending, id)
		}
		m.mu.Unlock()
		_ = conn.Close()
	}()
	for {
		var msg cdpIncoming
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		if msg.ID == 0 {
			if msg.Method == "Page.loadEventFired" || msg.Method == "Page.frameStoppedLoading" {
				select {
				case m.loadCh <- struct{}{}:
				default:
				}
			}
			continue
		}
		m.mu.Lock()
		ch := m.pending[msg.ID]
		delete(m.pending, msg.ID)
		m.mu.Unlock()
		if ch == nil {
			continue
		}
		if msg.Error != nil {
			ch <- cdpReply{Err: errors.New(msg.Error.Message)}
			continue
		}
		ch <- cdpReply{Result: msg.Result}
	}
}

func (m *cdpManager) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := m.ensureConn(ctx); err != nil {
		return nil, err
	}
	m.mu.Lock()
	conn := m.conn
	if conn == nil {
		m.mu.Unlock()
		return nil, errors.New("cdp not connected")
	}
	m.nextID++
	id := m.nextID
	ch := make(chan cdpReply, 1)
	m.pending[id] = ch
	m.mu.Unlock()

	payload := map[string]any{"id": id, "method": method}
	if params != nil {
		payload["params"] = params
	}
	m.writeMu.Lock()
	err := conn.WriteJSON(payload)
	m.writeMu.Unlock()
	if err != nil {
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		m.mu.Lock()
		delete(m.pending, id)
		m.mu.Unlock()
		return nil, ctx.Err()
	case rep := <-ch:
		if rep.Err != nil {
			return nil, rep.Err
		}
		return rep.Result, nil
	}
}

func (m *cdpManager) eval(ctx context.Context, expression string) (json.RawMessage, error) {
	raw, err := m.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expression,
		"returnByValue": true,
	})
	if err != nil {
		return nil, err
	}
	var wrapped struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, err
	}
	if len(wrapped.ExceptionDetails) > 0 && string(wrapped.ExceptionDetails) != "null" {
		text := string(wrapped.ExceptionDetails)
		if len(text) > 240 {
			text = text[:240]
		}
		return nil, fmt.Errorf("js exception: %s", text)
	}
	if len(wrapped.Result.Value) == 0 {
		return nil, errors.New("empty js result")
	}
	return wrapped.Result.Value, nil
}

func (m *cdpManager) snapshot(ctx context.Context) (pageSnap, error) {
	if err := m.ensureConn(ctx); err != nil {
		return pageSnap{}, err
	}
	raw, err := m.eval(ctx, snapshotJS)
	if err != nil {
		return pageSnap{}, err
	}
	var snap pageSnap
	if err := json.Unmarshal(raw, &snap); err != nil {
		return pageSnap{}, err
	}
	return snap, nil
}

func (m *cdpManager) resolve(ctx context.Context, ref string) (resolved, error) {
	raw, err := m.eval(ctx, resolveExpr(ref))
	if err != nil {
		return resolved{}, err
	}
	var geom resolved
	if err := json.Unmarshal(raw, &geom); err != nil {
		return resolved{}, err
	}
	if !geom.OK {
		msg := geom.Error
		if msg == "" {
			msg = staleRefError(ref)
		}
		return resolved{}, errors.New(msg)
	}
	return geom, nil
}

func (m *cdpManager) navigate(ctx context.Context, target string) error {
	_, _ = m.call(ctx, "Page.enable", nil)
	var prevHref string
	if raw, err := m.eval(ctx, "location.href"); err == nil {
		_ = json.Unmarshal(raw, &prevHref)
	}
	for {
		select {
		case <-m.loadCh:
		default:
			goto drained
		}
	}
drained:
	if _, err := m.call(ctx, "Page.navigate", map[string]any{"url": target}); err != nil {
		m.reset()
		_, _ = m.call(ctx, "Page.enable", nil)
		if _, err2 := m.call(ctx, "Page.navigate", map[string]any{"url": target}); err2 != nil {
			return err2
		}
	}
	m.waitReady(ctx, prevHref)
	return nil
}

func (m *cdpManager) waitReady(ctx context.Context, prevHref string) {
	started := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		select {
		case <-m.loadCh:
			return
		default:
		}
		if raw, err := m.eval(waitCtx, "document.readyState"); err == nil {
			var state string
			if json.Unmarshal(raw, &state) == nil && (state == "interactive" || state == "complete") {
				if prevHref == "" || time.Since(started) > 600*time.Millisecond {
					return
				}
				if hRaw, hErr := m.eval(waitCtx, "location.href"); hErr == nil {
					var href string
					if json.Unmarshal(hRaw, &href) == nil && href != "" && href != prevHref && state == "complete" {
						return
					}
				}
			}
		}
		if waitCtx.Err() != nil {
			return
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-m.loadCh:
			timer.Stop()
			return
		case <-waitCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (m *cdpManager) reset() {
	m.mu.Lock()
	conn := m.conn
	m.conn = nil
	m.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func (m *cdpManager) click(ctx context.Context, x, y float64) error {
	steps := []map[string]any{
		{"type": "mouseMoved", "x": x, "y": y},
		{"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1},
		{"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1},
	}
	for _, params := range steps {
		if _, err := m.call(ctx, "Input.dispatchMouseEvent", params); err != nil {
			return err
		}
	}
	return nil
}

func (m *cdpManager) insertText(ctx context.Context, text string) error {
	_, err := m.call(ctx, "Input.insertText", map[string]any{"text": text})
	return err
}

func (m *cdpManager) capturePNG(ctx context.Context) (string, error) {
	raw, err := m.call(ctx, "Page.captureScreenshot", map[string]any{"format": "png"})
	if err != nil {
		return "", err
	}
	var body struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", err
	}
	if body.Data == "" {
		return "", errors.New("empty screenshot")
	}
	return body.Data, nil
}

func (m *cdpManager) pressChord(ctx context.Context, spec string) error {
	mods, main, err := parseChord(spec)
	if err != nil {
		return err
	}
	mask := 0
	for _, mod := range mods {
		mask |= mod.bit
		if err := m.keyEvent(ctx, "keyDown", mod, 0); err != nil {
			return err
		}
	}
	if err := m.keyEvent(ctx, "keyDown", main, mask); err != nil {
		return err
	}
	if err := m.keyEvent(ctx, "keyUp", main, mask); err != nil {
		return err
	}
	for i := len(mods) - 1; i >= 0; i-- {
		if err := m.keyEvent(ctx, "keyUp", mods[i], 0); err != nil {
			return err
		}
	}
	return nil
}

func (m *cdpManager) keyEvent(ctx context.Context, kind string, key keySpec, mask int) error {
	params := map[string]any{
		"type":                  kind,
		"key":                   key.key,
		"code":                  key.code,
		"windowsVirtualKeyCode": key.vk,
		"nativeVirtualKeyCode":  key.vk,
		"modifiers":             mask,
	}
	if kind == "keyDown" && key.text != "" && mask == 0 {
		params["text"] = key.text
		params["unmodifiedText"] = key.text
	}
	_, err := m.call(ctx, "Input.dispatchKeyEvent", params)
	return err
}

type keySpec struct {
	key  string
	code string
	text string
	vk   int
	bit  int
}

const (
	modAlt   = 1
	modCtrl  = 2
	modMeta  = 4
	modShift = 8
)

func parseChord(spec string) ([]keySpec, keySpec, error) {
	parts := strings.Split(spec, "+")
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			cleaned = append(cleaned, part)
		}
	}
	if len(cleaned) == 0 {
		return nil, keySpec{}, errors.New("key required")
	}
	var mods []keySpec
	for _, part := range cleaned[:len(cleaned)-1] {
		key, err := lookupKey(part)
		if err != nil {
			return nil, keySpec{}, err
		}
		if key.bit == 0 {
			return nil, keySpec{}, fmt.Errorf("unsupported modifier %q", part)
		}
		mods = append(mods, key)
	}
	main, err := lookupKey(cleaned[len(cleaned)-1])
	if err != nil {
		return nil, keySpec{}, err
	}
	return mods, main, nil
}

func lookupKey(name string) (keySpec, error) {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return keySpec{}, errors.New("key required")
	}
	if spec, ok := knownKeys[low]; ok {
		return spec, nil
	}
	runes := []rune(name)
	if len(runes) == 1 {
		ch := runes[0]
		spec := keySpec{key: string(ch), code: string(ch), text: string(ch), vk: int(ch)}
		switch {
		case ch >= 'a' && ch <= 'z':
			spec.code = "Key" + strings.ToUpper(string(ch))
			spec.vk = int(ch - 'a' + 'A')
		case ch >= 'A' && ch <= 'Z':
			spec.code = "Key" + string(ch)
		case ch >= '0' && ch <= '9':
			spec.code = "Digit" + string(ch)
		}
		return spec, nil
	}
	pretty := strings.ToUpper(low[:1]) + low[1:]
	return keySpec{key: pretty, code: pretty}, nil
}

var knownKeys = map[string]keySpec{
	"enter":      {key: "Enter", code: "Enter", text: "\r", vk: 13},
	"return":     {key: "Enter", code: "Enter", text: "\r", vk: 13},
	"escape":     {key: "Escape", code: "Escape", vk: 27},
	"esc":        {key: "Escape", code: "Escape", vk: 27},
	"tab":        {key: "Tab", code: "Tab", vk: 9},
	"backspace":  {key: "Backspace", code: "Backspace", vk: 8},
	"delete":     {key: "Delete", code: "Delete", vk: 46},
	"del":        {key: "Delete", code: "Delete", vk: 46},
	"arrowup":    {key: "ArrowUp", code: "ArrowUp", vk: 38},
	"up":         {key: "ArrowUp", code: "ArrowUp", vk: 38},
	"arrowdown":  {key: "ArrowDown", code: "ArrowDown", vk: 40},
	"down":       {key: "ArrowDown", code: "ArrowDown", vk: 40},
	"arrowleft":  {key: "ArrowLeft", code: "ArrowLeft", vk: 37},
	"left":       {key: "ArrowLeft", code: "ArrowLeft", vk: 37},
	"arrowright": {key: "ArrowRight", code: "ArrowRight", vk: 39},
	"right":      {key: "ArrowRight", code: "ArrowRight", vk: 39},
	"space":      {key: " ", code: "Space", text: " ", vk: 32},
	"home":       {key: "Home", code: "Home", vk: 36},
	"end":        {key: "End", code: "End", vk: 35},
	"pageup":     {key: "PageUp", code: "PageUp", vk: 33},
	"page_up":    {key: "PageUp", code: "PageUp", vk: 33},
	"pagedown":   {key: "PageDown", code: "PageDown", vk: 34},
	"page_down":  {key: "PageDown", code: "PageDown", vk: 34},
	"control":    {key: "Control", code: "ControlLeft", vk: 17, bit: modCtrl},
	"ctrl":       {key: "Control", code: "ControlLeft", vk: 17, bit: modCtrl},
	"shift":      {key: "Shift", code: "ShiftLeft", vk: 16, bit: modShift},
	"alt":        {key: "Alt", code: "AltLeft", vk: 18, bit: modAlt},
	"meta":       {key: "Meta", code: "MetaLeft", vk: 91, bit: modMeta},
	"cmd":        {key: "Meta", code: "MetaLeft", vk: 91, bit: modMeta},
	"command":    {key: "Meta", code: "MetaLeft", vk: 91, bit: modMeta},
}
