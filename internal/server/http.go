package server

import (
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/engine"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/redact"
	"github.com/jiwei/agent-sandbox/internal/sandbox"
	"github.com/jiwei/agent-sandbox/internal/store"
)

const sessionCookieName = "zeno_session"

// Server serves the Zeno v2 REST API, WebSocket streams, and embedded SPA frontend.
type Server struct {
	cfg        config.Config
	st         *store.Store
	auth       *auth.Service
	sb         *sandbox.Manager
	coord      *engine.Coordinator
	bus        *events.Bus
	vncUpgrade websocket.Upgrader
	wsUpgrade  websocket.Upgrader
	loginRL    *rateLimiter
	registerRL *rateLimiter
	codeRL     *rateLimiter
}

func NewHTTPHandler(
	cfg config.Config,
	st *store.Store,
	authSvc *auth.Service,
	sbMgr *sandbox.Manager,
	coord *engine.Coordinator,
	bus *events.Bus,
	webFS fs.FS,
) http.Handler {
	s := &Server{
		cfg:   cfg,
		st:    st,
		auth:  authSvc,
		sb:    sbMgr,
		coord: coord,
		bus:   bus,
		vncUpgrade: websocket.Upgrader{
			CheckOrigin:  checkSameOrigin,
			Subprotocols: []string{"binary"},
		},
		wsUpgrade: websocket.Upgrader{
			CheckOrigin: checkSameOrigin,
		},
		loginRL:    newRateLimiter(15, time.Minute),
		registerRL: newRateLimiter(6, time.Minute),
		codeRL:     newRateLimiter(5, time.Minute),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.HandleFunc("GET /api/public", s.handlePublic)

	mux.HandleFunc("GET /api/auth/me", s.handleAuthMe)
	mux.HandleFunc("POST /api/auth/send-code", s.withRateLimit(s.codeRL, s.handleSendCode))
	mux.HandleFunc("POST /api/auth/register", s.withRateLimit(s.registerRL, s.handleRegister))
	mux.HandleFunc("POST /api/auth/login", s.withRateLimit(s.loginRL, s.handleLogin))
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)

	mux.HandleFunc("GET /api/profiles", s.requireAuth(s.handleListProfiles))
	mux.HandleFunc("GET /api/admin/profiles", s.requireAdmin(s.handleAdminListProfiles))
	mux.HandleFunc("PUT /api/admin/profiles/{id}", s.requireAdmin(s.handleAdminUpsertProfile))
	mux.HandleFunc("DELETE /api/admin/profiles/{id}", s.requireAdmin(s.handleAdminDeleteProfile))

	mux.HandleFunc("GET /api/sandbox", s.requireAuth(s.handleSandboxStatus))
	mux.HandleFunc("POST /api/sandbox/wake", s.requireAuth(s.handleSandboxWake))
	mux.HandleFunc("POST /api/sandbox/freeze", s.requireAuth(s.handleSandboxFreeze))
	mux.HandleFunc("POST /api/sandbox/stop", s.requireAuth(s.handleSandboxStop))
	mux.HandleFunc("POST /api/sandbox/reset", s.requireAuth(s.handleSandboxReset))
	mux.HandleFunc("POST /api/sandbox/takeover", s.requireAuth(s.handleSandboxTakeover))
	mux.HandleFunc("GET /api/sandbox/files", s.requireAuth(s.handleSandboxFiles))
	mux.HandleFunc("GET /api/sandbox/file", s.requireAuth(s.handleSandboxReadFile))
	mux.HandleFunc("GET /api/sandbox/download", s.requireAuth(s.handleSandboxDownload))
	mux.HandleFunc("GET /api/sandbox/screenshot", s.requireAuth(s.handleSandboxScreenshot))

	mux.HandleFunc("GET /api/threads", s.requireAuth(s.handleListThreads))
	mux.HandleFunc("POST /api/threads", s.requireAuth(s.handleCreateThread))
	mux.HandleFunc("GET /api/threads/{id}", s.requireAuth(s.handleGetThread))
	mux.HandleFunc("PATCH /api/threads/{id}", s.requireAuth(s.handleUpdateThread))
	mux.HandleFunc("DELETE /api/threads/{id}", s.requireAuth(s.handleDeleteThread))
	mux.HandleFunc("POST /api/threads/{id}/attachments", s.requireAuth(s.handleUploadAttachment))
	mux.HandleFunc("POST /api/threads/{id}/turns", s.requireAuth(s.handleStartTurn))
	mux.HandleFunc("POST /api/threads/{id}/abort", s.requireAuth(s.handleAbortTurn))

	mux.HandleFunc("GET /ws/events", s.requireAuth(s.handleEventsWS))
	mux.HandleFunc("GET /ws/vnc", s.requireAuth(s.handleVNCWS))

	if webFS != nil {
		mux.Handle("/", spaHandler(webFS))
	}
	return withRecoveryAndHeaders(mux)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if _, err := os.Stat(s.cfg.DataDir); err != nil {
		writeError(w, http.StatusServiceUnavailable, "data directory unavailable")
		return
	}
	if _, err := s.st.CountUsers(); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ready": true})
}

func (s *Server) handlePublic(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"public_url":         s.cfg.PublicURL,
		"email_verification": s.auth.EmailVerificationRequired(),
		"max_users":          s.cfg.MaxUsers,
	})
}

func (s *Server) requireAuth(fn func(http.ResponseWriter, *http.Request, model.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.auth.Authenticate(s.extractToken(r))
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		fn(w, r, u)
	}
}

func (s *Server) requireAdmin(fn func(http.ResponseWriter, *http.Request, model.User)) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request, u model.User) {
		if !u.IsAdmin() {
			writeError(w, http.StatusForbidden, "admin privileges required")
			return
		}
		fn(w, r, u)
	})
}

func (s *Server) extractToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
		return c.Value
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func spaHandler(root fs.FS) http.Handler {
	fileSrv := http.FileServer(http.FS(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}
		if f, err := root.Open(clean); err == nil {
			_ = f.Close()
			fileSrv.ServeHTTP(w, r)
			return
		}
		// Serve index.html for client-side routes without redirecting.
		raw, err := fs.ReadFile(root, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(raw)
	})
}

func checkSameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func withRecoveryAndHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic recovered: %s", redact.Text(toString(rec)))
				writeError(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func toString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
