package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jiwei/agent-sandbox/internal/model"
)

func main() {
	addr := flag.String("addr", ":18080", "listen address inside guest")
	workspace := flag.String("workspace", "/workspace", "default workspace directory")
	display := flag.String("display", ":0", "X11 display for GUI/browser")
	flag.Parse()

	if err := os.MkdirAll(*workspace, 0o755); err != nil {
		log.Fatalf("mkdir workspace %s: %v", *workspace, err)
	}

	srv := &guestServer{
		workspace: *workspace,
		display:   *display,
		cursorX:   640,
		cursorY:   400,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", srv.handleHealth)
	mux.HandleFunc("POST /time/sync", srv.handleTimeSync)
	mux.HandleFunc("POST /exec", srv.handleExec)
	mux.HandleFunc("POST /files/read", srv.handleFileRead)
	mux.HandleFunc("POST /files/write", srv.handleFileWrite)
	mux.HandleFunc("GET /files/list", srv.handleFileList)
	mux.HandleFunc("POST /browser/action", srv.handleBrowserAction)
	mux.HandleFunc("GET /screenshot", srv.handleScreenshot)

	log.Printf("guest-agent listening on %s (workspace=%s display=%s)", *addr, *workspace, *display)
	if err := http.ListenAndServe(*addr, mux); err != nil {
		log.Fatal(err)
	}
}

type guestServer struct {
	workspace string
	display   string
	cursorMu  sync.Mutex
	cursorX   int
	cursorY   int
}

func (s *guestServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"timestamp": time.Now().Unix(),
	})
}

func (s *guestServer) handleTimeSync(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UnixNano int64 `json:"unix_nano"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.UnixNano <= 0 {
		http.Error(w, "unix_nano required", http.StatusBadRequest)
		return
	}
	tv := syscall.NsecToTimeval(body.UnixNano)
	if err := syscall.Settimeofday(&tv); err != nil {
		// Fallback to passwordless sudo date when guest-agent runs as non-root user (e.g. ubuntu).
		ts := fmt.Sprintf("@%d", body.UnixNano/1e9)
		if out, sErr := exec.Command("sudo", "date", "-u", "-s", ts).CombinedOutput(); sErr != nil {
			http.Error(w, fmt.Sprintf("settimeofday: %v / sudo date: %v (%s)", err, sErr, string(out)), http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"synced": true})
}

func (s *guestServer) handleExec(w http.ResponseWriter, r *http.Request) {
	var req model.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Cmd) == "" {
		http.Error(w, "cmd required", http.StatusBadRequest)
		return
	}

	workdir := s.workspace
	if req.Workdir != "" {
		workdir = resolvePath(s.workspace, req.Workdir)
	}
	timeout := 30 * time.Second
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	start := time.Now()
	cmd := exec.CommandContext(ctx, "bash", "-lc", req.Cmd)
	cmd.Dir = workdir
	cmd.Env = append(os.Environ(), "DISPLAY="+s.display)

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

	writeJSON(w, http.StatusOK, model.ExecResult{
		Stdout:     stdout.String(),
		Stderr:     stderr.String(),
		ExitCode:   exitCode,
		DurationMs: time.Since(start).Milliseconds(),
	})
}

func (s *guestServer) handleFileRead(w http.ResponseWriter, r *http.Request) {
	var req model.FileReadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	target := resolvePath(s.workspace, req.Path)
	raw, err := os.ReadFile(target)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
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
	content := ""
	if start <= end && start <= len(lines) {
		content = strings.Join(lines[start-1:end], "\n")
	}
	writeJSON(w, http.StatusOK, model.FileReadResult{
		Path:    req.Path,
		Content: content,
		Lines:   len(lines),
	})
}

func (s *guestServer) handleFileWrite(w http.ResponseWriter, r *http.Request) {
	var req model.FileWriteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	target := resolvePath(s.workspace, req.Path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := os.WriteFile(target, []byte(req.Content), 0o644); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": target})
}

func (s *guestServer) handleFileList(w http.ResponseWriter, r *http.Request) {
	dir := r.URL.Query().Get("path")
	target := resolvePath(s.workspace, dir)
	items, err := os.ReadDir(target)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	entries := make([]model.FileEntry, 0, len(items))
	for _, it := range items {
		info, _ := it.Info()
		var size int64
		if info != nil {
			size = info.Size()
		}
		entries = append(entries, model.FileEntry{
			Name:  it.Name(),
			Path:  filepath.ToSlash(filepath.Join(dir, it.Name())),
			IsDir: it.IsDir(),
			Size:  size,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *guestServer) handleBrowserAction(w http.ResponseWriter, r *http.Request) {
	var req model.BrowserActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var msg string
	switch req.Action {
	case "open":
		if req.URL == "" {
			http.Error(w, "url required", http.StatusBadRequest)
			return
		}
		browserBin := findBrowserBin()
		if browserBin == "" {
			http.Error(w, "no chromium/chrome binary found", http.StatusInternalServerError)
			return
		}
		if err := exec.CommandContext(ctx, "pgrep", "-x", "chrome").Run(); err == nil {
			// Browser already running: open URL in a new tab of the existing window.
			openCmd := exec.CommandContext(ctx, browserBin, "--no-sandbox", "--test-type", "--user-data-dir=/workspace/.chrome", req.URL)
			openCmd.Env = append(os.Environ(), "DISPLAY="+s.display)
			_ = openCmd.Start()
			time.Sleep(1200 * time.Millisecond)
		} else {
			// Clear stale SingletonLock files left over from container/VM snapshot commits.
			_ = exec.Command("bash", "-lc", "rm -f /workspace/.chrome/Singleton* /home/ubuntu/.config/google-chrome/Singleton*").Run()
			_ = os.MkdirAll("/workspace/.chrome", 0o755)
			cmd := exec.CommandContext(ctx, "bash", "-lc",
				fmt.Sprintf("nohup %s --no-sandbox --test-type --disable-infobars --disable-dev-shm-usage --disable-gpu --no-first-run --no-default-browser-check --start-maximized --user-data-dir=/workspace/.chrome --remote-debugging-port=9222 %q >/tmp/chrome.log 2>&1 &", browserBin, req.URL))
			cmd.Env = append(os.Environ(), "DISPLAY="+s.display)
			_ = cmd.Start()
			time.Sleep(2200 * time.Millisecond)
		}
		msg = "opened " + req.URL
	case "move":
		if err := s.runXdotool(ctx, s.smoothMoveArgs(req.X, req.Y)...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = fmt.Sprintf("moved to (%d, %d)", req.X, req.Y)
	case "click":
		args := append(s.smoothMoveArgs(req.X, req.Y), "click", "1")
		if err := s.runXdotool(ctx, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = fmt.Sprintf("clicked (%d, %d)", req.X, req.Y)
	case "double_click":
		args := append(s.smoothMoveArgs(req.X, req.Y), "click", "--repeat", "2", "--delay", "80", "1")
		if err := s.runXdotool(ctx, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = fmt.Sprintf("double-clicked (%d, %d)", req.X, req.Y)
	case "right_click":
		args := append(s.smoothMoveArgs(req.X, req.Y), "click", "3")
		if err := s.runXdotool(ctx, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = fmt.Sprintf("right-clicked (%d, %d)", req.X, req.Y)
	case "drag":
		args := append(s.smoothMoveArgs(req.X, req.Y), "mousedown", "1")
		args = append(args, s.smoothMoveArgsFrom(req.X, req.Y, req.ToX, req.ToY)...)
		args = append(args, "mouseup", "1")
		if err := s.runXdotool(ctx, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = fmt.Sprintf("dragged (%d,%d)->(%d,%d)", req.X, req.Y, req.ToX, req.ToY)
	case "scroll":
		var args []string
		if req.X > 0 || req.Y > 0 {
			args = append(args, s.smoothMoveArgs(req.X, req.Y)...)
		}
		dy := req.DeltaY
		if dy == 0 && req.DeltaX == 0 {
			dy = 300
		}
		if dy != 0 {
			btn := "5" // scroll down
			if dy < 0 {
				btn = "4" // scroll up
				dy = -dy
			}
			ticks := (dy + 80) / 90
			if ticks < 1 {
				ticks = 1
			} else if ticks > 12 {
				ticks = 12
			}
			args = append(args, "click", "--repeat", fmt.Sprint(ticks), "--delay", "35", btn)
		}
		if req.DeltaX != 0 {
			dx := req.DeltaX
			btn := "7" // scroll right
			if dx < 0 {
				btn = "6" // scroll left
				dx = -dx
			}
			ticks := (dx + 80) / 90
			if ticks < 1 {
				ticks = 1
			} else if ticks > 10 {
				ticks = 10
			}
			args = append(args, "click", "--repeat", fmt.Sprint(ticks), "--delay", "35", btn)
		}
		if err := s.runXdotool(ctx, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = fmt.Sprintf("scrolled (dx=%d, dy=%d) at (%d, %d)", req.DeltaX, req.DeltaY, req.X, req.Y)
	case "type":
		if req.Text != "" {
			if err := s.runXdotool(ctx, "type", "--delay", "18", req.Text); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if req.Key != "" {
			if err := s.runXdotool(ctx, "key", req.Key); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		msg = "typed input"
	case "key":
		if req.Key == "" {
			http.Error(w, "key required", http.StatusBadRequest)
			return
		}
		if err := s.runXdotool(ctx, "key", req.Key); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		msg = "pressed key " + req.Key
	case "screenshot":
		msg = "captured screenshot"
	default:
		http.Error(w, "unsupported action: "+req.Action, http.StatusBadRequest)
		return
	}

	pngBytes, err := s.captureDisplayPNG(ctx)
	b64 := ""
	if err == nil {
		b64 = base64.StdEncoding.EncodeToString(pngBytes)
	}
	writeJSON(w, http.StatusOK, model.BrowserActionResult{
		OK:            true,
		Message:       msg,
		URL:           req.URL,
		ScreenshotB64: b64,
	})
}

func (s *guestServer) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	pngBytes, err := s.captureDisplayPNG(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(pngBytes)
}

func (s *guestServer) captureDisplayPNG(ctx context.Context) ([]byte, error) {
	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("shot-%d.png", time.Now().UnixNano()))
	defer os.Remove(tmp)

	cmd := exec.CommandContext(ctx, "scrot", tmp)
	cmd.Env = append(os.Environ(), "DISPLAY="+s.display)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("scrot failed: %v (%s)", err, string(out))
	}
	return os.ReadFile(tmp)
}

func (s *guestServer) smoothMoveArgs(targetX, targetY int) []string {
	s.cursorMu.Lock()
	startX, startY := s.cursorX, s.cursorY
	s.cursorX, s.cursorY = targetX, targetY
	s.cursorMu.Unlock()
	return s.smoothMoveArgsFrom(startX, startY, targetX, targetY)
}

func (s *guestServer) smoothMoveArgsFrom(startX, startY, targetX, targetY int) []string {
	const steps = 12
	args := make([]string, 0, steps*5)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		// Cubic ease-in-out interpolation for natural cursor motion
		var ease float64
		if t < 0.5 {
			ease = 4 * t * t * t
		} else {
			p := -2*t + 2
			ease = 1 - (p*p*p)/2
		}
		ix := startX + int(float64(targetX-startX)*ease)
		iy := startY + int(float64(targetY-startY)*ease)
		args = append(args, "mousemove", fmt.Sprint(ix), fmt.Sprint(iy), "sleep", "0.015")
	}
	return args
}

func (s *guestServer) runXdotool(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "xdotool", args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+s.display)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("xdotool %v: %w (%s)", args, err, string(out))
	}
	return nil
}

func findBrowserBin() string {
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

func resolvePath(workspace, p string) string {
	if p == "" || p == "." {
		return workspace
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(workspace, filepath.Clean(p))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
