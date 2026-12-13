package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jiwei/agent-sandbox/internal/model"
)

func (s *Server) handleSandboxStatus(w http.ResponseWriter, r *http.Request, u model.User) {
	sb, err := s.sb.Status(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb})
}

func (s *Server) handleSandboxWake(w http.ResponseWriter, r *http.Request, u model.User) {
	sb, err := s.sb.Wake(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb})
}

func (s *Server) handleSandboxFreeze(w http.ResponseWriter, r *http.Request, u model.User) {
	sb, err := s.sb.Freeze(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb})
}

func (s *Server) handleSandboxStop(w http.ResponseWriter, r *http.Request, u model.User) {
	sb, err := s.sb.Stop(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb})
}

func (s *Server) handleSandboxReset(w http.ResponseWriter, r *http.Request, u model.User) {
	sb, err := s.sb.Reset(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb})
}

func (s *Server) handleSandboxTakeover(w http.ResponseWriter, r *http.Request, u model.User) {
	var body struct {
		Active bool `json:"active"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	sb, err := s.sb.SetTakeover(r.Context(), u, body.Active)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sandbox": sb})
}

func (s *Server) handleSandboxFiles(w http.ResponseWriter, r *http.Request, u model.User) {
	dir := r.URL.Query().Get("path")
	entries, err := s.sb.ListFiles(r.Context(), u, dir)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if entries == nil {
		entries = []model.FileEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleSandboxReadFile(w http.ResponseWriter, r *http.Request, u model.User) {
	filePath := r.URL.Query().Get("path")
	if strings.TrimSpace(filePath) == "" {
		writeError(w, http.StatusBadRequest, "path required")
		return
	}
	res, err := s.sb.ReadFile(r.Context(), u, model.FileReadRequest{Path: filePath})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSandboxDownload(w http.ResponseWriter, r *http.Request, u model.User) {
	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		writeError(w, http.StatusBadRequest, "path required")
		return
	}
	sb, err := s.sb.Status(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rel := strings.TrimPrefix(filepath.Clean("/"+strings.TrimPrefix(reqPath, "/workspace")), "/")
	full := filepath.Join(sb.WorkspaceDir, rel)
	if !strings.HasPrefix(full, sb.WorkspaceDir) {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(full)))
	_, _ = io.Copy(w, f)
}

func (s *Server) handleSandboxScreenshot(w http.ResponseWriter, r *http.Request, u model.User) {
	raw, err := s.sb.Screenshot(r.Context(), u)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(raw)
}

func (s *Server) handleVNCWS(w http.ResponseWriter, r *http.Request, u model.User) {
	s.sb.BeginWatch(u.ID)
	defer s.sb.EndWatch(u.ID)

	sb, err := s.sb.Wake(r.Context(), u)
	if err != nil || sb.VNCPort <= 0 {
		writeError(w, http.StatusServiceUnavailable, "sandbox vnc unavailable")
		return
	}

	wsConn, err := s.vncUpgrade.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer wsConn.Close()

	tcpConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", sb.VNCPort), 5*time.Second)
	if err != nil {
		return
	}
	defer tcpConn.Close()

	errCh := make(chan error, 2)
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
	go func() {
		for {
			mt, data, err := wsConn.ReadMessage()
			if err != nil {
				errCh <- err
				return
			}
			if mt == websocket.BinaryMessage || mt == websocket.TextMessage {
				if _, wErr := tcpConn.Write(data); wErr != nil {
					errCh <- wErr
					return
				}
			}
		}
	}()
	<-errCh
}
