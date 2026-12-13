package main

import (
	"bytes"
	"context"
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
	}

	log.Printf("guest-agent listening on %s (workspace=%s display=%s)", *addr, *workspace, *display)
	if err := http.ListenAndServe(*addr, srv.handler()); err != nil {
		log.Fatal(err)
	}
}

type guestServer struct {
	workspace string
	display   string
	cdpURL    string
	run       func(ctx context.Context, name string, args ...string) ([]byte, error)

	cdpOnce sync.Once
	cdp     *cdpManager
}

func (s *guestServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /time/sync", s.handleTimeSync)
	mux.HandleFunc("POST /exec", s.handleExec)
	mux.HandleFunc("POST /files/read", s.handleFileRead)
	mux.HandleFunc("POST /files/write", s.handleFileWrite)
	mux.HandleFunc("GET /files/list", s.handleFileList)
	mux.HandleFunc("POST /browser/action", s.handleBrowserAction)
	mux.HandleFunc("POST /desktop/action", s.handleDesktopAction)
	mux.HandleFunc("GET /screenshot", s.handleScreenshot)
	return mux
}

func (s *guestServer) exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	if s.run != nil {
		return s.run(ctx, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+s.display)
	return cmd.CombinedOutput()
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
	if out, err := s.exec(ctx, "scrot", tmp); err != nil {
		return nil, fmt.Errorf("scrot failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return os.ReadFile(tmp)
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
