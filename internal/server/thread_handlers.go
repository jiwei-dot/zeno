package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/store"
)

func (s *Server) handleListThreads(w http.ResponseWriter, _ *http.Request, u model.User) {
	threads, err := s.st.ListThreads(u.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if threads == nil {
		threads = []model.Thread{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
}

func (s *Server) handleCreateThread(w http.ResponseWriter, r *http.Request, u model.User) {
	var body struct {
		Title     string `json:"title"`
		ProfileID string `json:"profile_id"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body)
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		title = "New Thread"
	}

	var prof model.EngineProfile
	if body.ProfileID != "" {
		if p, err := s.st.GetProfile(body.ProfileID); err == nil && p.Enabled {
			prof = p
		}
	}
	if prof.ID == "" {
		if list, err := s.st.ListProfiles(true); err == nil && len(list) > 0 {
			prof = list[0]
		}
	}

	now := time.Now().UTC()
	th := model.Thread{
		ID:        uuid.NewString(),
		UserID:    u.ID,
		Title:     title,
		ProfileID: prof.ID,
		Engine:    prof.Engine,
		ModelID:   prof.ModelID,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.st.CreateThread(th); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"thread": th})
}

func (s *Server) handleGetThread(w http.ResponseWriter, r *http.Request, u model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	th, err := s.st.GetThread(u.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	items, err := s.st.ListThreadItems(th.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if items == nil {
		items = []model.ThreadItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread":  th,
		"items":   items,
		"running": s.coord.IsRunning(th.ID),
	})
}

func (s *Server) handleUpdateThread(w http.ResponseWriter, r *http.Request, u model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	th, err := s.st.GetThread(u.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var body struct {
		Title     string `json:"title"`
		ProfileID string `json:"profile_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		title = th.Title
	}
	profileID := th.ProfileID
	engine := th.Engine
	modelID := th.ModelID
	if body.ProfileID != "" {
		p, err := s.st.GetProfile(body.ProfileID)
		if err != nil || !p.Enabled {
			writeError(w, http.StatusBadRequest, "profile not available")
			return
		}
		profileID = p.ID
		engine = p.Engine
		modelID = p.ModelID
	}
	if err := s.st.UpdateThread(u.ID, th.ID, title, profileID, engine, modelID); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	updated, _ := s.st.GetThread(u.ID, th.ID)
	writeJSON(w, http.StatusOK, map[string]any{"thread": updated})
}

func (s *Server) handleDeleteThread(w http.ResponseWriter, r *http.Request, u model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	_ = s.coord.Abort(u.ID, id)
	if err := s.st.DeleteThread(u.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request, u model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	if _, err := s.st.GetThread(u.ID, id); err != nil {
		writeError(w, http.StatusNotFound, "thread not found")
		return
	}
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid multipart upload")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "file field required")
		return
	}
	defer file.Close()

	sb, err := s.sb.Status(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	uploadDir := filepath.Join(sb.WorkspaceDir, ".zeno-uploads")
	if err := os.MkdirAll(uploadDir, 0o777); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	attID := uuid.NewString()
	safeName := filepath.Base(hdr.Filename)
	if safeName == "" || safeName == "." || safeName == ".." {
		safeName = "attachment"
	}
	diskName := attID[:8] + "-" + safeName
	dstPath := filepath.Join(uploadDir, diskName)
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	n, copyErr := io.Copy(out, io.LimitReader(file, 32<<20))
	_ = out.Close()
	if copyErr != nil {
		writeError(w, http.StatusInternalServerError, copyErr.Error())
		return
	}
	att := model.Attachment{
		ID:            attID,
		Name:          safeName,
		ContentType:   hdr.Header.Get("Content-Type"),
		Size:          n,
		WorkspacePath: "/workspace/.zeno-uploads/" + diskName,
	}
	writeJSON(w, http.StatusCreated, map[string]any{"attachment": att})
}

func (s *Server) handleStartTurn(w http.ResponseWriter, r *http.Request, u model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	var body struct {
		Message     string             `json:"message"`
		ProfileID   string             `json:"profile_id"`
		Attachments []model.Attachment `json:"attachments"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	turnID, userItem, err := s.coord.StartTurn(u, id, body.Message, body.ProfileID, body.Attachments)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"turn_id":   turnID,
		"user_item": userItem,
	})
}

func (s *Server) handleAbortTurn(w http.ResponseWriter, r *http.Request, u model.User) {
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.coord.Abort(u.ID, id); err != nil {
		writeError(w, http.StatusNotFound, "thread not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleEventsWS(w http.ResponseWriter, r *http.Request, u model.User) {
	conn, err := s.wsUpgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	ch, unsub := s.bus.Subscribe(u.ID)
	defer unsub()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-done:
			return
		case <-ping.C:
			if err := conn.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(5*time.Second)); err != nil {
				return
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := conn.WriteJSON(ev); err != nil {
				return
			}
		}
	}
}
