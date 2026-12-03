package server

import (
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/brain"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/mcp"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/scheduler"
)

const sessionCookieName = "zeno_session"

//go:embed web
var webFS embed.FS

// HTTPServer serves the REST API, MCP endpoint, WebSocket streams, and embedded web UI.
type HTTPServer struct {
	sched      *scheduler.Scheduler
	drv        driver.SandboxDriver
	bus        *events.Bus
	mcp        *mcp.Server
	brain      *brain.Manager
	auth       *auth.Store
	mailer     *auth.Mailer
	upgrader   websocket.Upgrader
	wsUpgrader websocket.Upgrader
	loginRL    *rateLimiter
	registerRL *rateLimiter
	sendCodeRL *rateLimiter
}

// NewHTTPServer builds the HTTP handler with all routes wired.
func NewHTTPServer(sched *scheduler.Scheduler, drv driver.SandboxDriver, bus *events.Bus, mcpSrv *mcp.Server, brainMgr *brain.Manager, authStore *auth.Store, mailer *auth.Mailer) http.Handler {
	if mailer == nil {
		mailer = &auth.Mailer{}
	}
	s := &HTTPServer{
		sched:  sched,
		drv:    drv,
		bus:    bus,
		mcp:    mcpSrv,
		brain:  brainMgr,
		auth:   authStore,
		mailer: mailer,
		upgrader: websocket.Upgrader{
			CheckOrigin:  checkSameOrigin,
			Subprotocols: []string{"binary"},
		},
		wsUpgrader: websocket.Upgrader{
			CheckOrigin: checkSameOrigin,
		},
		loginRL:    newRateLimiter(15, time.Minute),
		registerRL: newRateLimiter(6, time.Minute),
		sendCodeRL: newRateLimiter(5, time.Minute),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.HandleFunc("GET /api/public", s.handlePublic)
	mux.HandleFunc("GET /api/auth/me", s.handleAuthMe)
	mux.HandleFunc("POST /api/auth/send-code", s.withRateLimit(s.sendCodeRL, s.handleAuthSendCode))
	mux.HandleFunc("POST /api/auth/register", s.withRateLimit(s.registerRL, s.handleAuthRegister))
	mux.HandleFunc("POST /api/auth/login", s.withRateLimit(s.loginRL, s.handleAuthLogin))
	mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)

	mux.HandleFunc("GET /api/tenant", s.requireAuth(s.handleTenantGet))
	mux.HandleFunc("PATCH /api/tenant", s.requireAuth(s.handleTenantPatch))
	mux.HandleFunc("POST /api/tenant/members", s.requireAuth(s.handleTenantAddMember))
	mux.HandleFunc("DELETE /api/tenant/members/{user}", s.requireAuth(s.handleTenantRemoveMember))
	mux.HandleFunc("GET /api/admin/tenants", s.requireAuth(s.handleAdminTenants))
	mux.HandleFunc("PATCH /api/admin/tenants/{id}", s.requireAuth(s.handleAdminTenantPatch))

	mux.HandleFunc("GET /api/cluster", s.requireAuth(s.handleCluster))
	mux.HandleFunc("POST /api/sandboxes/{user}/wake", s.requireSelf(s.handleWake))
	mux.HandleFunc("POST /api/sandboxes/{user}/pause", s.requireSelf(s.handlePause))
	mux.HandleFunc("POST /api/sandboxes/{user}/suspend", s.requireSelf(s.handleSuspend))
	mux.HandleFunc("POST /api/sandboxes/{user}/stop", s.requireSelf(s.handleStop))
	mux.HandleFunc("POST /api/sandboxes/{user}/takeover", s.requireSelf(s.handleTakeover))
	mux.HandleFunc("POST /api/sandboxes/{user}/exec", s.requireSelf(s.handleExec))
	mux.HandleFunc("POST /api/sandboxes/{user}/browser", s.requireSelf(s.handleBrowser))
	mux.HandleFunc("GET /api/sandboxes/{user}/files", s.requireSelf(s.handleListFiles))
	mux.HandleFunc("GET /api/sandboxes/{user}/file", s.requireSelf(s.handleReadFile))
	mux.HandleFunc("GET /api/sandboxes/{user}/download", s.requireSelf(s.handleDownloadFile))
	mux.HandleFunc("GET /api/sandboxes/{user}/screenshot", s.requireSelf(s.handleScreenshot))

	mux.HandleFunc("GET /api/brain/config", s.requireAuth(func(w http.ResponseWriter, r *http.Request, u auth.User) {
		s.handleBrainGetConfig(w, u)
	}))
	mux.HandleFunc("POST /api/brain/config", s.requireAuth(func(w http.ResponseWriter, r *http.Request, u auth.User) {
		s.handleBrainUpdateConfig(w, r, u)
	}))
	mux.HandleFunc("GET /api/brain/{user}/status", s.requireSelf(s.handleBrainStatus))
	mux.HandleFunc("GET /api/brain/{user}/sessions", s.requireSelf(s.handleBrainSessions))
	mux.HandleFunc("POST /api/brain/{user}/sessions/{session}", s.requireSelf(s.handleBrainOpenSession))
	mux.HandleFunc("GET /api/brain/{user}/history", s.requireSelf(s.handleBrainHistory))
	mux.HandleFunc("POST /api/brain/{user}/chat", s.requireSelf(s.handleBrainChat))
	mux.HandleFunc("POST /api/brain/{user}/attachments", s.requireSelf(s.handleBrainAttachments))
	mux.HandleFunc("POST /api/brain/{user}/abort", s.requireSelf(s.handleBrainAbort))
	mux.HandleFunc("POST /api/brain/{user}/reclaim", s.requireSelf(s.handleBrainReclaim))
	mux.HandleFunc("POST /api/brain/{user}/reset", s.requireSelf(s.handleBrainReset))

	mux.HandleFunc("/mcp", s.handleMCPLoopbackOnly)
	mux.HandleFunc("GET /ws/events/{user}", s.requireSelf(s.handleEventsWS))
	mux.HandleFunc("GET /ws/vnc/{user}", s.requireSelf(s.handleVNCProxyWS))

	subWeb, _ := fs.Sub(webFS, "web")
	mux.Handle("/", http.FileServer(http.FS(subWeb)))
	return withRecoveryAndSecurityHeaders(mux)
}

func (s *HTTPServer) extractToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(authz, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	}
	return ""
}

func (s *HTTPServer) requireAuth(fn func(http.ResponseWriter, *http.Request, auth.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.auth.Authenticate(s.extractToken(r))
		if !ok {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		fn(w, r, u)
	}
}

func (s *HTTPServer) requireSelf(fn http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request, u auth.User) {
		target := strings.ToLower(strings.TrimSpace(r.PathValue("user")))
		if target == "" || target != u.Username {
			http.Error(w, "forbidden: sandbox belongs to another user", http.StatusForbidden)
			return
		}
		fn(w, r)
	})
}

func (s *HTTPServer) handleMCPLoopbackOnly(w http.ResponseWriter, r *http.Request) {
	// The public listener no longer authorizes MCP. Container traffic uses the internal listener.
	http.Error(w, "credential required", http.StatusUnauthorized)
}

func withRecoveryAndSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("http panic on %s %s: %s", r.Method, r.URL.Path, redact.Text(fmt.Sprint(rec)))
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func checkSameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	reqHost := strings.TrimSpace(r.Header.Get("X-Forwarded-Host"))
	if reqHost == "" {
		reqHost = r.Host
	} else if idx := strings.Index(reqHost, ","); idx >= 0 {
		reqHost = strings.TrimSpace(reqHost[:idx])
	}
	return strings.EqualFold(u.Host, reqHost)
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func (s *HTTPServer) withRateLimit(rl *rateLimiter, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !rl.Allow(clientIP(r)) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "too many requests, please try again later", http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

func (s *HTTPServer) handlePublic(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"service":      "zeno",
		"public_url":   strings.TrimRight(strings.TrimSpace(os.Getenv("ZENO_PUBLIC_URL")), "/"),
		"auth":         "required",
		"multi_tenant": true,
		"resume": map[string]string{
			"memory": "milliseconds",
			"disk":   "snapshot when a slot is taken",
			"cold":   "boot",
		},
		"providers": brain.ProviderIDs(),
	})
}

func (s *HTTPServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"service": "zeno",
	})
}

func (s *HTTPServer) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if err := s.sched.Ready(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(time.Until(exp).Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *HTTPServer) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	u, ok := s.auth.Authenticate(s.extractToken(r))
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated":               false,
			"has_users":                   s.auth.UserCount() > 0,
			"email_verification_required": s.mailer.Configured(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":               true,
		"email_verification_required": s.mailer.Configured(),
		"user":                        u,
	})
}

func (s *HTTPServer) handleAuthSendCode(w http.ResponseWriter, r *http.Request) {
	if !s.mailer.Configured() {
		http.Error(w, "email verification service is not configured", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	code, err := s.auth.RequestEmailCode(body.Email)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, auth.ErrUserExists):
			status = http.StatusConflict
		case errors.Is(err, auth.ErrCodeCooldown):
			status = http.StatusTooManyRequests
		}
		http.Error(w, err.Error(), status)
		return
	}
	if err := s.mailer.SendVerificationCode(strings.ToLower(strings.TrimSpace(body.Email)), code); err != nil {
		http.Error(w, "failed to send verification email: "+err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"cooldown_sec": 60,
	})
}

func (s *HTTPServer) handleAuthRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email       string `json:"email"`
		Code        string `json:"code"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	var (
		u   auth.User
		tok string
		exp time.Time
		err error
	)
	if s.mailer.Configured() {
		u, tok, exp, err = s.auth.RegisterWithEmail(body.Email, body.Code, body.DisplayName, body.Password)
	} else {
		u, tok, exp, err = s.auth.RegisterDirect(body.Email, body.DisplayName, body.Password)
	}
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, auth.ErrUserExists) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	s.sched.EnsureUser(u.ID)
	setSessionCookie(w, r, tok, exp)
	writeJSON(w, http.StatusCreated, map[string]any{
		"authenticated": true,
		"user":          u,
	})
}

func (s *HTTPServer) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	identifier := body.Email
	if identifier == "" {
		identifier = body.Username
	}
	u, tok, exp, err := s.auth.Login(identifier, body.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	s.sched.EnsureUser(u.ID)
	setSessionCookie(w, r, tok, exp)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": true,
		"user":          u,
	})
}

func (s *HTTPServer) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	_ = s.auth.Logout(s.extractToken(r))
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type clusterView struct {
	model.ClusterSnapshot
	TenantID   string `json:"tenant_id,omitempty"`
	TenantName string `json:"tenant_name,omitempty"`
	TenantRole string `json:"tenant_role,omitempty"`
}

func (s *HTTPServer) handleCluster(w http.ResponseWriter, _ *http.Request, u auth.User) {
	s.sched.EnsureUser(u.ID)
	snap := s.sched.Snapshot()
	allowed := map[string]struct{}{}
	for _, id := range s.auth.VisibleSandboxIDs(u) {
		allowed[id] = struct{}{}
	}
	mine := make([]*model.Sandbox, 0, len(allowed))
	for _, sb := range snap.Sandboxes {
		if _, ok := allowed[sb.UserID]; ok {
			mine = append(mine, sb)
		}
	}
	snap.Sandboxes = mine
	if u.Role != "admin" {
		snap.QueueDepth = 0
		used := 0
		for _, sb := range mine {
			if sb.State == model.StateRunning || sb.State == model.StatePaused {
				used++
			}
		}
		snap.UsedSlots = used
		if u.TenantMaxSlots > 0 {
			snap.MaxSlots = u.TenantMaxSlots
		}
	}
	writeJSON(w, http.StatusOK, clusterView{
		ClusterSnapshot: snap,
		TenantID:        u.TenantID,
		TenantName:      u.TenantName,
		TenantRole:      u.TenantRole,
	})
}

func (s *HTTPServer) handleWake(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	sb, err := s.sched.Wake(r.Context(), user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, sb)
}

func (s *HTTPServer) handlePause(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.sched.Pause(r.Context(), user, "manual pause"); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	sb, _ := s.sched.GetSandbox(user)
	writeJSON(w, http.StatusOK, sb)
}

func (s *HTTPServer) handleSuspend(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.sched.Suspend(r.Context(), user, "manual suspend"); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, s.sched.Snapshot())
}

func (s *HTTPServer) handleStop(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.sched.Stop(r.Context(), user); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.sched.Snapshot())
}

func (s *HTTPServer) handleTakeover(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	var body struct {
		Active bool `json:"active"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.sched.SetTakeover(user, body.Active)
	sb, _ := s.sched.GetSandbox(user)
	writeJSON(w, http.StatusOK, sb)
}

func (s *HTTPServer) handleExec(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	var req model.ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.mcp.ExecuteTool(r.Context(), user, "bash_exec", map[string]any{
		"cmd":         req.Cmd,
		"workdir":     req.Workdir,
		"timeout_sec": float64(req.TimeoutSec),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *HTTPServer) handleBrowser(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	var req model.BrowserActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	toolName := "browser_" + req.Action
	res, err := s.mcp.ExecuteTool(r.Context(), user, toolName, map[string]any{
		"url":     req.URL,
		"x":       float64(req.X),
		"y":       float64(req.Y),
		"to_x":    float64(req.ToX),
		"to_y":    float64(req.ToY),
		"delta_x": float64(req.DeltaX),
		"delta_y": float64(req.DeltaY),
		"text":    req.Text,
		"key":     req.Key,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *HTTPServer) handleListFiles(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	dir := r.URL.Query().Get("path")
	res, err := s.mcp.ExecuteTool(r.Context(), user, "file_list", map[string]any{"path": dir})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *HTTPServer) handleReadFile(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	p := r.URL.Query().Get("path")
	res, err := s.mcp.ExecuteTool(r.Context(), user, "file_read", map[string]any{"path": p})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *HTTPServer) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if rawPath == "" || strings.ContainsRune(rawPath, 0) {
		http.Error(w, "path required", http.StatusBadRequest)
		return
	}
	clean := path.Clean("/" + strings.TrimPrefix(rawPath, "/"))
	if strings.HasPrefix(rawPath, "/") && !strings.HasPrefix(clean, "/workspace") {
		http.Error(w, "only /workspace files can be downloaded", http.StatusForbidden)
		return
	}
	target := clean
	if !strings.HasPrefix(target, "/workspace") {
		target = path.Join("/workspace", clean)
	}
	if target == "/workspace" || strings.Contains(target, "..") {
		http.Error(w, "invalid file path", http.StatusBadRequest)
		return
	}

	sb, err := s.sched.AcquireForExec(r.Context(), user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	defer s.sched.ReleaseExec(user)

	var data []byte
	if s.drv.Name() == "mock" {
		res, readErr := s.drv.ReadFile(r.Context(), sb, model.FileReadRequest{Path: strings.TrimPrefix(target, "/workspace/")})
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusNotFound)
			return
		}
		data = []byte(res.Content)
	} else {
		quoted := "'" + strings.ReplaceAll(target, "'", "'\"'\"'") + "'"
		cmd := fmt.Sprintf("test -f %s && sz=$(stat -c%%s %s) && [ \"$sz\" -le 52428800 ] && base64 -w0 -- %s", quoted, quoted, quoted)
		res, execErr := s.drv.Exec(r.Context(), sb, model.ExecRequest{Cmd: cmd, TimeoutSec: 30})
		if execErr != nil || res.ExitCode != 0 {
			http.Error(w, "file not found or too large (max 50MB)", http.StatusNotFound)
			return
		}
		decoded, decErr := base64.StdEncoding.DecodeString(strings.TrimSpace(res.Stdout))
		if decErr != nil {
			http.Error(w, "failed to decode file", http.StatusInternalServerError)
			return
		}
		data = decoded
	}

	name := filepath.Base(target)
	ct := mime.TypeByExtension(filepath.Ext(name))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(name, `"`, "_")))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

func (s *HTTPServer) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	sb, ok := s.sched.GetSandbox(user)
	if !ok {
		http.Error(w, "unknown user", http.StatusNotFound)
		return
	}

	if sb.State == model.StateRunning {
		pngBytes, err := s.drv.GetScreenshot(r.Context(), sb)
		if err == nil && len(pngBytes) > 0 {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
			return
		}
	}

	if b64 := s.sched.LastThumbnail(user); b64 != "" {
		if raw, err := base64.StdEncoding.DecodeString(b64); err == nil {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(raw)
			return
		}
	}
	http.Error(w, "no screenshot available while "+string(sb.State), http.StatusNotFound)
}

func (s *HTTPServer) handleEventsWS(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	conn, err := s.wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	if user != "*" {
		s.sched.AddWatcher(user, 1)
		defer s.sched.AddWatcher(user, -1)
	}

	hist, ch, unsub := s.bus.Subscribe(user)
	defer unsub()

	for _, ev := range hist {
		if err := conn.WriteJSON(ev); err != nil {
			return
		}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	pingTicker := time.NewTicker(20 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-done:
			return
		case <-pingTicker.C:
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		case ev := <-ch:
			if err := conn.WriteJSON(ev); err != nil {
				return
			}
		}
	}
}

// handleVNCProxyWS bridges a browser noVNC WebSocket directly to the active QEMU VNC TCP port.
func (s *HTTPServer) handleVNCProxyWS(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	sb, err := s.sched.Wake(r.Context(), user)
	if err != nil || sb.VNCPort <= 0 {
		http.Error(w, "sandbox VNC unavailable", http.StatusServiceUnavailable)
		return
	}

	tcpConn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(sb.VNCPort), 5*time.Second)
	if err != nil {
		http.Error(w, "dial VNC port: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer tcpConn.Close()

	wsConn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer wsConn.Close()

	s.sched.AddWatcher(user, 1)
	defer s.sched.AddWatcher(user, -1)

	errCh := make(chan error, 2)
	// TCP -> WebSocket (binary RFB frames)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := tcpConn.Read(buf)
			if n > 0 {
				if wErr := wsConn.WriteMessage(websocket.BinaryMessage, buf[:n]); wErr != nil {
					errCh <- wErr
					return
				}
			}
			if err != nil {
				errCh <- err
				return
			}
		}
	}()

	// WebSocket -> TCP
	go func() {
		for {
			msgType, reader, err := wsConn.NextReader()
			if err != nil {
				errCh <- err
				return
			}
			if msgType != websocket.BinaryMessage && msgType != websocket.TextMessage {
				continue
			}
			if _, err := io.Copy(tcpConn, reader); err != nil {
				errCh <- err
				return
			}
		}
	}()

	<-errCh
}

func canEditModel(u auth.User) bool {
	return u.Role == "admin"
}

type brainConfigResponse struct {
	brain.BrainConfig
	Catalog       []brain.ProviderSpec `json:"catalog"`
	Editable      bool                 `json:"editable"`
	SharedDefault bool                 `json:"shared_default"`
}

func (s *HTTPServer) handleBrainGetConfig(w http.ResponseWriter, u auth.User) {
	if !canEditModel(u) {
		cfg := s.brain.EffectiveConfig(u.ID, true)
		writeJSON(w, http.StatusOK, map[string]any{
			"configured": cfg.ModelID != "" && cfg.APIKey != "",
			"model_id":   cfg.ModelID,
			"editable":   false,
		})
		return
	}
	cfg := stripKeys(s.brain.GetConfig(true))
	writeJSON(w, http.StatusOK, brainConfigResponse{
		BrainConfig: cfg,
		Catalog:     brain.Catalog(),
		Editable:    true,
	})
}

func stripKeys(cfg brain.BrainConfig) brain.BrainConfig {
	cfg.APIKey = ""
	for i := range cfg.Providers {
		cfg.Providers[i].APIKey = ""
	}
	return cfg
}

func (s *HTTPServer) handleBrainUpdateConfig(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !canEditModel(u) {
		http.Error(w, "forbidden: administrator privileges required", http.StatusForbidden)
		return
	}
	var cfg brain.BrainConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.brain.UpdateConfig(cfg); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	view := stripKeys(s.brain.GetConfig(true))
	writeJSON(w, http.StatusOK, brainConfigResponse{
		BrainConfig: view,
		Catalog:     brain.Catalog(),
		Editable:    true,
	})
}

func (s *HTTPServer) handleBrainStatus(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	writeJSON(w, http.StatusOK, s.brain.Status(user))
}

func (s *HTTPServer) handleBrainSessions(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	writeJSON(w, http.StatusOK, map[string]any{"sessions": s.brain.Sessions(user)})
}

func (s *HTTPServer) handleBrainOpenSession(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.brain.OpenSession(user, r.PathValue("session")); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, s.brain.Status(user))
}

func (s *HTTPServer) handleBrainHistory(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	msgs, err := s.brain.History(user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages":    msgs,
		"server_time": time.Now().UTC(),
	})
}

func (s *HTTPServer) handleBrainChat(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	var body struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
	defer cancel()
	if err := s.brain.Prompt(ctx, user, body.Message); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, s.brain.Status(user))
}

func (s *HTTPServer) handleBrainAbort(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.brain.Abort(user); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.brain.Status(user))
}

func (s *HTTPServer) handleBrainReclaim(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.brain.Reclaim(user, "manual brain reclaim"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.brain.Status(user))
}

func (s *HTTPServer) handleBrainReset(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	if err := s.brain.ResetSession(user); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, s.brain.Status(user))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
