package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jiwei/agent-sandbox/internal/auth"
)

func writeTenantError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, auth.ErrForbidden):
		status = http.StatusForbidden
	case errors.Is(err, auth.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, auth.ErrUserInOtherTenant):
		status = http.StatusConflict
	}
	http.Error(w, err.Error(), status)
}

func (s *HTTPServer) handleTenantGet(w http.ResponseWriter, _ *http.Request, u auth.User) {
	view, err := s.auth.TenantFor(u)
	if err != nil {
		writeTenantError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *HTTPServer) handleTenantPatch(w http.ResponseWriter, r *http.Request, u auth.User) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	view, err := s.auth.RenameTenant(u, body.Name)
	if err != nil {
		writeTenantError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *HTTPServer) handleTenantAddMember(w http.ResponseWriter, r *http.Request, u auth.User) {
	var body struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	view, err := s.auth.AddMember(u, body.Email)
	if err != nil {
		writeTenantError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *HTTPServer) handleTenantRemoveMember(w http.ResponseWriter, r *http.Request, u auth.User) {
	view, err := s.auth.RemoveMember(u, r.PathValue("user"))
	if err != nil {
		writeTenantError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *HTTPServer) handleAdminTenants(w http.ResponseWriter, _ *http.Request, u auth.User) {
	list, err := s.auth.ListTenants(u)
	if err != nil {
		writeTenantError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenants": list})
}

func (s *HTTPServer) handleAdminTenantPatch(w http.ResponseWriter, r *http.Request, u auth.User) {
	var body struct {
		MaxSlots *int `json:"max_slots"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.MaxSlots == nil {
		http.Error(w, "max_slots is required", http.StatusBadRequest)
		return
	}
	summary, err := s.auth.SetTenantQuota(u, r.PathValue("id"), *body.MaxSlots)
	if err != nil {
		writeTenantError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}
