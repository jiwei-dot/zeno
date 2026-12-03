package driver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
)

type mockBrowserState struct {
	URL        string   `json:"url"`
	Title      string   `json:"title"`
	LastAction string   `json:"last_action"`
	CursorX    int      `json:"cursor_x"`
	CursorY    int      `json:"cursor_y"`
	Logs       []string `json:"logs"`
}

// MockDriver executes commands and file operations inside per-user local directories
// while simulating VM boot/suspend/resume latency and rendering live browser PNG frames.
type MockDriver struct {
	cfg     config.Config
	mu      sync.Mutex
	browser map[string]*mockBrowserState
	paused  map[string]bool
}

// NewMockDriver creates a local simulation driver that requires no QEMU binary.
func NewMockDriver(cfg config.Config) *MockDriver {
	return &MockDriver{
		cfg:     cfg,
		browser: make(map[string]*mockBrowserState),
		paused:  make(map[string]bool),
	}
}

func (d *MockDriver) Name() string { return "mock" }

func (d *MockDriver) workspaceDir(userID string) string {
	return filepath.Join(d.cfg.DataDir, "workspaces", userID)
}

func (d *MockDriver) snapshotFile(userID, tag string) string {
	return filepath.Join(d.cfg.DataDir, "snapshots", fmt.Sprintf("%s.%s.json", userID, tag))
}

func (d *MockDriver) EnsureDisk(_ context.Context, userID string) (string, error) {
	ws := d.workspaceDir(userID)
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return "", err
	}
	readme := filepath.Join(ws, "README.txt")
	if _, err := os.Stat(readme); os.IsNotExist(err) {
		_ = os.WriteFile(readme, []byte(fmt.Sprintf("Cloud Computer Workspace for %s\n", userID)), 0o644)
	}
	return ws, nil
}

func (d *MockDriver) Start(ctx context.Context, sb *model.Sandbox, slot int, loadSnapshotTag string) (*StartInfo, error) {
	ws, err := d.EnsureDisk(ctx, sb.UserID)
	if err != nil {
		return nil, err
	}

	// Simulate realistic boot vs snapshot-restore timing.
	delay := 450 * time.Millisecond
	if loadSnapshotTag != "" {
		delay = 220 * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(delay):
	}

	state := &mockBrowserState{
		URL:        "https://example.com",
		Title:      "New Tab",
		LastAction: "booted",
		CursorX:    320,
		CursorY:    220,
	}
	if loadSnapshotTag != "" {
		if raw, err := os.ReadFile(d.snapshotFile(sb.UserID, loadSnapshotTag)); err == nil {
			_ = json.Unmarshal(raw, state)
			state.LastAction = "resumed from snapshot"
		}
	}

	d.mu.Lock()
	d.browser[sb.UserID] = state
	delete(d.paused, sb.UserID)
	d.mu.Unlock()

	return &StartInfo{
		PID:      10000 + slot,
		AgentURL: fmt.Sprintf("mock://slot-%d/%s", slot, sb.UserID),
		VNCPort:  d.cfg.BaseVNCPort + slot,
		DiskPath: ws,
	}, nil
}

func (d *MockDriver) Pause(_ context.Context, sb *model.Sandbox) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.browser[sb.UserID]; !ok {
		return fmt.Errorf("sandbox %s is not running", sb.UserID)
	}
	d.paused[sb.UserID] = true
	return nil
}

func (d *MockDriver) Resume(_ context.Context, sb *model.Sandbox) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.browser[sb.UserID]; !ok {
		return fmt.Errorf("sandbox %s is not running", sb.UserID)
	}
	delete(d.paused, sb.UserID)
	return nil
}

func (d *MockDriver) Suspend(ctx context.Context, sb *model.Sandbox, snapshotTag string) error {
	if err := os.MkdirAll(filepath.Join(d.cfg.DataDir, "snapshots"), 0o755); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(180 * time.Millisecond):
	}

	d.mu.Lock()
	state := d.browser[sb.UserID]
	d.mu.Unlock()

	if state != nil {
		raw, _ := json.MarshalIndent(state, "", "  ")
		_ = os.WriteFile(d.snapshotFile(sb.UserID, snapshotTag), raw, 0o644)
	}
	return nil
}

func (d *MockDriver) Stop(_ context.Context, sb *model.Sandbox) error {
	d.mu.Lock()
	delete(d.browser, sb.UserID)
	delete(d.paused, sb.UserID)
	d.mu.Unlock()
	return nil
}

func (d *MockDriver) Exec(ctx context.Context, sb *model.Sandbox, req model.ExecRequest) (*model.ExecResult, error) {
	ws := d.workspaceDir(sb.UserID)
	workdir := ws
	if req.Workdir != "" {
		resolved, err := safeJoin(ws, req.Workdir)
		if err != nil {
			return nil, err
		}
		workdir = resolved
	}

	timeout := 30 * time.Second
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	cmd := exec.CommandContext(execCtx, "bash", "-lc", req.Cmd)
	cmd.Dir = workdir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
			if stderr.Len() == 0 {
				stderr.WriteString(err.Error())
			}
		}
	}

	return &model.ExecResult{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		ExitCode:   exitCode,
		DurationMs: time.Since(start).Milliseconds(),
	}, nil
}

func (d *MockDriver) ReadFile(_ context.Context, sb *model.Sandbox, req model.FileReadRequest) (*model.FileReadResult, error) {
	target, err := safeJoin(d.workspaceDir(sb.UserID), req.Path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(raw), "\n")
	start := 1
	if req.StartLine > 0 {
		start = req.StartLine
	}
	end := len(lines)
	if req.EndLine > 0 && req.EndLine < end {
		end = req.EndLine
	}
	if start > end || start > len(lines) {
		return &model.FileReadResult{Path: req.Path, Content: "", Lines: len(lines)}, nil
	}
	return &model.FileReadResult{
		Path:    req.Path,
		Content: strings.Join(lines[start-1:end], "\n"),
		Lines:   len(lines),
	}, nil
}

func (d *MockDriver) WriteFile(_ context.Context, sb *model.Sandbox, req model.FileWriteRequest) error {
	target, err := safeJoin(d.workspaceDir(sb.UserID), req.Path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.WriteFile(target, []byte(req.Content), 0o644)
}

func (d *MockDriver) ListFiles(_ context.Context, sb *model.Sandbox, dir string) ([]model.FileEntry, error) {
	ws := d.workspaceDir(sb.UserID)
	target, err := safeJoin(ws, dir)
	if err != nil {
		return nil, err
	}
	items, err := os.ReadDir(target)
	if err != nil {
		return nil, err
	}
	entries := make([]model.FileEntry, 0, len(items))
	for _, it := range items {
		info, _ := it.Info()
		var size int64
		if info != nil {
			size = info.Size()
		}
		rel, _ := filepath.Rel(ws, filepath.Join(target, it.Name()))
		entries = append(entries, model.FileEntry{
			Name:  it.Name(),
			Path:  filepath.ToSlash(rel),
			IsDir: it.IsDir(),
			Size:  size,
		})
	}
	return entries, nil
}

func (d *MockDriver) BrowserAction(ctx context.Context, sb *model.Sandbox, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	d.mu.Lock()
	st, ok := d.browser[sb.UserID]
	if !ok {
		st = &mockBrowserState{URL: "about:blank", Title: "Blank", CursorX: 320, CursorY: 220}
		d.browser[sb.UserID] = st
	}

	switch req.Action {
	case "open":
		if req.URL != "" {
			st.URL = req.URL
			st.Title = "Page: " + req.URL
		}
		st.LastAction = "open " + st.URL
	case "move":
		st.CursorX = req.X
		st.CursorY = req.Y
		st.LastAction = fmt.Sprintf("move (%d, %d)", req.X, req.Y)
	case "click", "double_click", "right_click":
		st.CursorX = req.X
		st.CursorY = req.Y
		st.LastAction = fmt.Sprintf("%s (%d, %d)", req.Action, req.X, req.Y)
	case "drag":
		st.CursorX = req.ToX
		st.CursorY = req.ToY
		st.LastAction = fmt.Sprintf("drag (%d,%d)->(%d,%d)", req.X, req.Y, req.ToX, req.ToY)
	case "scroll":
		if req.X > 0 || req.Y > 0 {
			st.CursorX = req.X
			st.CursorY = req.Y
		}
		st.LastAction = fmt.Sprintf("scroll (dy=%d)", req.DeltaY)
	case "type":
		st.LastAction = fmt.Sprintf("type %q", req.Text)
	case "key":
		st.LastAction = fmt.Sprintf("key %q", req.Key)
	case "screenshot":
		st.LastAction = "screenshot"
	default:
		d.mu.Unlock()
		return nil, fmt.Errorf("unsupported browser action %q", req.Action)
	}
	st.Logs = append(st.Logs, st.LastAction)
	if len(st.Logs) > 20 {
		st.Logs = st.Logs[len(st.Logs)-20:]
	}
	d.mu.Unlock()

	pngBytes, err := d.GetScreenshot(ctx, sb)
	if err != nil {
		return nil, err
	}
	return &model.BrowserActionResult{
		OK:            true,
		Message:       st.LastAction,
		URL:           st.URL,
		Title:         st.Title,
		ScreenshotB64: base64.StdEncoding.EncodeToString(pngBytes),
	}, nil
}

func (d *MockDriver) GetScreenshot(_ context.Context, sb *model.Sandbox) ([]byte, error) {
	d.mu.Lock()
	st := d.browser[sb.UserID]
	var urlStr, action string
	cx, cy := 320, 220
	if st != nil {
		urlStr = st.URL
		action = st.LastAction
		cx, cy = st.CursorX, st.CursorY
	}
	d.mu.Unlock()

	return renderMockScreenPNG(sb.UserID, sb.Slot, urlStr, action, cx, cy)
}

func safeJoin(base, rel string) (string, error) {
	if rel == "" || rel == "." || rel == "/" {
		return base, nil
	}
	clean := filepath.Clean(strings.TrimPrefix(rel, "/"))
	joined := filepath.Join(base, clean)
	if joined != base && !strings.HasPrefix(joined, base+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes workspace", rel)
	}
	return joined, nil
}

func renderMockScreenPNG(userID string, slot int, urlStr, action string, cx, cy int) ([]byte, error) {
	const w, h = 640, 400
	img := image.NewRGBA(image.Rect(0, 0, w, h))

	bg := color.RGBA{18, 22, 31, 255}
	bar := color.RGBA{30, 37, 52, 255}
	card := color.RGBA{25, 31, 44, 255}
	accent := color.RGBA{59, 130, 246, 255}
	border := color.RGBA{55, 65, 81, 255}
	cursorCol := color.RGBA{250, 204, 21, 255}

	fillRect(img, 0, 0, w, h, bg)
	// Browser top chrome bar
	fillRect(img, 16, 16, w-16, 54, bar)
	strokeRect(img, 16, 16, w-16, 54, border)
	// Address pill
	fillRect(img, 100, 24, w-30, 46, card)
	// Traffic dots
	fillRect(img, 28, 29, 40, 41, color.RGBA{239, 68, 68, 255})
	fillRect(img, 46, 29, 58, 41, color.RGBA{245, 158, 11, 255})
	fillRect(img, 64, 29, 76, 41, color.RGBA{34, 197, 94, 255})

	// Viewport card
	fillRect(img, 16, 66, w-16, h-16, card)
	strokeRect(img, 16, 66, w-16, h-16, border)

	// Accent banner inside viewport
	fillRect(img, 36, 86, w-36, 140, accent)
	// Content placeholder blocks
	fillRect(img, 36, 160, 300, 250, bar)
	fillRect(img, 318, 160, w-36, 250, bar)
	fillRect(img, 36, 268, w-36, 360, bar)

	// Draw cursor crosshair at (cx, cy) clamped inside viewport
	if cx < 20 {
		cx = 20
	} else if cx > w-20 {
		cx = w - 20
	}
	if cy < 20 {
		cy = 20
	} else if cy > h-20 {
		cy = h - 20
	}
	fillRect(img, cx-8, cy-2, cx+8, cy+2, cursorCol)
	fillRect(img, cx-2, cy-8, cx+2, cy+8, cursorCol)

	_ = userID
	_ = slot
	_ = urlStr
	_ = action

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func fillRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

func strokeRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	for x := x0; x < x1; x++ {
		img.SetRGBA(x, y0, c)
		img.SetRGBA(x, y1-1, c)
	}
	for y := y0; y < y1; y++ {
		img.SetRGBA(x0, y, c)
		img.SetRGBA(x1-1, y, c)
	}
}
