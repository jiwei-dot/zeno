package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/jiwei/agent-sandbox/internal/auth"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	u, ok := s.auth.Authenticate(s.extractToken(r))
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"user": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleSendCode(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if err := s.auth.SendRegistrationCode(body.Email); err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, auth.ErrUserExists):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, auth.ErrMailerNotConfigured):
			writeError(w, http.StatusBadRequest, "email verification is not enabled")
		default:
			writeError(w, http.StatusBadGateway, "failed to send verification email")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Email    string `json:"email"`
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	u, tok, err := s.auth.Register(body.Email, body.Username, body.Password, body.Code)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidInput), errors.Is(err, auth.ErrCodeRequired):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, auth.ErrUserExists):
			writeError(w, http.StatusConflict, err.Error())
		case errors.Is(err, auth.ErrUserLimit):
			writeError(w, http.StatusForbidden, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "registration failed")
		}
		return
	}
	setSessionCookie(w, r, tok)
	writeJSON(w, http.StatusCreated, map[string]any{"user": u})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Identifier string `json:"identifier"`
		Password   string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	u, tok, err := s.auth.Login(body.Identifier, body.Password)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	setSessionCookie(w, r, tok)
	writeJSON(w, http.StatusOK, map[string]any{"user": u})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.auth.Logout(s.extractToken(r))
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListProfiles(w http.ResponseWriter, _ *http.Request, _ model.User) {
	profiles, err := s.st.ListProfiles(true)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if profiles == nil {
		profiles = []model.EngineProfile{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
}

func (s *Server) handleAdminListProfiles(w http.ResponseWriter, _ *http.Request, _ model.User) {
	profiles, err := s.st.ListProfiles(false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if profiles == nil {
		profiles = []model.EngineProfile{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"profiles": profiles,
		"host_status": map[string]bool{
			"codex_available":        s.coord.AdapterAvailable(model.EngineCodex),
			"antigravity_available":  s.coord.AdapterAvailable(model.EngineAntigravity),
			"claude_image_available": s.coord.AdapterAvailable(model.EngineClaude),
			"grok_available":         s.coord.AdapterAvailable(model.EngineGrok),
		},
	})
}

func (s *Server) handleAdminUpsertProfile(w http.ResponseWriter, r *http.Request, _ model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Name            string           `json:"name"`
		Engine          model.EngineKind `json:"engine"`
		AuthMode        model.AuthMode   `json:"auth_mode"`
		APIFormat       model.APIFormat  `json:"api_format"`
		BaseURL         string           `json:"base_url"`
		APIKey          string           `json:"api_key"`
		KeepExistingKey bool             `json:"keep_existing_key"`
		ModelID         string           `json:"model_id"`
		Enabled         bool             `json:"enabled"`
		IsDefault       bool             `json:"is_default"`
		SortOrder       int              `json:"sort_order"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	err := s.st.UpsertProfile(store.ProfileInput{
		ID:              id,
		Name:            body.Name,
		Engine:          body.Engine,
		AuthMode:        body.AuthMode,
		APIFormat:       body.APIFormat,
		BaseURL:         body.BaseURL,
		APIKey:          body.APIKey,
		KeepExistingKey: body.KeepExistingKey,
		ModelID:         body.ModelID,
		Enabled:         body.Enabled,
		IsDefault:       body.IsDefault,
		SortOrder:       body.SortOrder,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	prof, err := s.st.GetProfile(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"profile": prof})
}

func (s *Server) handleAdminDeleteProfile(w http.ResponseWriter, r *http.Request, _ model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.st.DeleteProfile(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "profile not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
		MaxAge:   14 * 24 * 3600,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
		MaxAge:   -1,
	})
}
