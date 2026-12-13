package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/model"
)

func (s *guestServer) handleDesktopAction(w http.ResponseWriter, r *http.Request) {
	var req model.DesktopActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	res := model.DesktopActionResult{OK: true}
	switch req.Action {
	case "click":
		if err := s.runXdotool(ctx, "mousemove", "--sync", itoa(req.X), itoa(req.Y), "click", "1"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = fmt.Sprintf("clicked (%d, %d)", req.X, req.Y)
		res.CursorX, res.CursorY = req.X, req.Y
	case "double_click":
		if err := s.runXdotool(ctx, "mousemove", "--sync", itoa(req.X), itoa(req.Y), "click", "--repeat", "2", "--delay", "0", "1"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = fmt.Sprintf("double-clicked (%d, %d)", req.X, req.Y)
		res.CursorX, res.CursorY = req.X, req.Y
	case "right_click":
		if err := s.runXdotool(ctx, "mousemove", "--sync", itoa(req.X), itoa(req.Y), "click", "3"); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = fmt.Sprintf("right-clicked (%d, %d)", req.X, req.Y)
		res.CursorX, res.CursorY = req.X, req.Y
	case "drag":
		if err := s.runXdotool(ctx,
			"mousemove", "--sync", itoa(req.X), itoa(req.Y),
			"mousedown", "1",
			"mousemove", "--sync", itoa(req.ToX), itoa(req.ToY),
			"mouseup", "1",
		); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = fmt.Sprintf("dragged (%d,%d)->(%d,%d)", req.X, req.Y, req.ToX, req.ToY)
		res.CursorX, res.CursorY = req.ToX, req.ToY
	case "scroll":
		args := make([]string, 0, 16)
		if req.X != 0 || req.Y != 0 {
			args = append(args, "mousemove", "--sync", itoa(req.X), itoa(req.Y))
		}
		args = append(args, scrollButtonArgs(req.DeltaX, req.DeltaY)...)
		if len(args) == 0 {
			http.Error(w, "scroll delta required", http.StatusBadRequest)
			return
		}
		if err := s.runXdotool(ctx, args...); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = fmt.Sprintf("scrolled (dx=%d, dy=%d)", req.DeltaX, req.DeltaY)
		res.CursorX, res.CursorY = req.X, req.Y
	case "type":
		if req.Text != "" {
			if err := s.runXdotool(ctx, "type", "--delay", "0", "--", req.Text); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if req.Key != "" {
			if err := s.runXdotool(ctx, "key", normalizeX11Key(req.Key)); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		res.Message = "typed input"
	case "key":
		if strings.TrimSpace(req.Key) == "" {
			http.Error(w, "key required", http.StatusBadRequest)
			return
		}
		key := normalizeX11Key(req.Key)
		if err := s.runXdotool(ctx, "key", key); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = "pressed key " + key
	case "screenshot":
		pngBytes, err := s.captureDisplayPNG(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		res.Message = "captured screenshot"
		res.ScreenshotB64 = base64.StdEncoding.EncodeToString(pngBytes)
	default:
		http.Error(w, "unsupported action: "+req.Action, http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *guestServer) runXdotool(ctx context.Context, args ...string) error {
	out, err := s.exec(ctx, "xdotool", args...)
	if err != nil {
		return fmt.Errorf("xdotool %v: %w (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func scrollButtonArgs(deltaX, deltaY int) []string {
	var args []string
	if btn, ticks, ok := scrollTicks(deltaY, "5", "4"); ok {
		args = append(args, "click", "--repeat", strconv.Itoa(ticks), "--delay", "0", btn)
	}
	if btn, ticks, ok := scrollTicks(deltaX, "7", "6"); ok {
		args = append(args, "click", "--repeat", strconv.Itoa(ticks), "--delay", "0", btn)
	}
	return args
}

func scrollTicks(delta int, positiveBtn, negativeBtn string) (string, int, bool) {
	if delta == 0 {
		return "", 0, false
	}
	btn := positiveBtn
	if delta < 0 {
		btn = negativeBtn
		delta = -delta
	}
	ticks := (delta + 80) / 90
	if ticks < 1 {
		ticks = 1
	} else if ticks > 12 {
		ticks = 12
	}
	return btn, ticks, true
}

func normalizeX11Key(key string) string {
	parts := strings.Split(key, "+")
	for i, part := range parts {
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "enter", "return":
			parts[i] = "Return"
		case "esc", "escape":
			parts[i] = "Escape"
		case "ctrl", "control":
			parts[i] = "ctrl"
		case "alt":
			parts[i] = "alt"
		case "shift":
			parts[i] = "shift"
		case "meta", "super", "cmd", "command":
			parts[i] = "super"
		case "backspace":
			parts[i] = "BackSpace"
		case "delete", "del":
			parts[i] = "Delete"
		case "arrowup", "up":
			parts[i] = "Up"
		case "arrowdown", "down":
			parts[i] = "Down"
		case "arrowleft", "left":
			parts[i] = "Left"
		case "arrowright", "right":
			parts[i] = "Right"
		case "pageup", "page_up":
			parts[i] = "Page_Up"
		case "pagedown", "page_down":
			parts[i] = "Page_Down"
		case "space":
			parts[i] = "space"
		case "tab":
			parts[i] = "Tab"
		case "home":
			parts[i] = "Home"
		case "end":
			parts[i] = "End"
		default:
			parts[i] = strings.TrimSpace(part)
		}
	}
	return strings.Join(parts, "+")
}

func itoa(n int) string { return strconv.Itoa(n) }
