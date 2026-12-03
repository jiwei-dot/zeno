package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/model"
)

const (
	maxAttachmentBytes = 8 << 20
	maxAttachments     = 8
)

func (s *HTTPServer) handleBrainAttachments(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	r.Body = http.MaxBytesReader(w, r.Body, maxAttachments*maxAttachmentBytes)
	if err := r.ParseMultipartForm(maxAttachments * maxAttachmentBytes); err != nil {
		http.Error(w, "附件太大或格式不对", http.StatusBadRequest)
		return
	}
	headers := r.MultipartForm.File["file"]
	if len(headers) == 0 || len(headers) > maxAttachments {
		http.Error(w, "请选择 1 到 8 个文件", http.StatusBadRequest)
		return
	}
	sb, err := s.sched.Wake(r.Context(), user)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	placed := make([]map[string]string, 0, len(headers))
	for _, header := range headers {
		if header.Size > maxAttachmentBytes {
			http.Error(w, header.Filename+" 超过 8MB", http.StatusBadRequest)
			return
		}
		src, err := header.Open()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, readErr := io.ReadAll(io.LimitReader(src, maxAttachmentBytes+1))
		src.Close()
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadRequest)
			return
		}
		if len(data) > maxAttachmentBytes {
			http.Error(w, header.Filename+" 超过 8MB", http.StatusBadRequest)
			return
		}
		guestPath, err := placeAttachment(r.Context(), s.drv, sb, header.Filename, data)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		placed = append(placed, map[string]string{
			"name": safeUploadName(header.Filename),
			"path": guestPath,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": placed})
}

func placeAttachment(ctx context.Context, drv driver.SandboxDriver, sb *model.Sandbox, name string, data []byte) (string, error) {
	safe := safeUploadName(name)
	if safe == "" {
		return "", fmt.Errorf("文件名无效")
	}
	rel := path.Join("uploads", safe)
	guestPath := "/workspace/" + rel
	if utf8.Valid(data) && !bytes.Contains(data, []byte{0}) {
		if err := drv.WriteFile(ctx, sb, model.FileWriteRequest{Path: rel, Content: string(data)}); err != nil {
			return "", err
		}
		return guestPath, nil
	}
	if err := writeGuestBinary(ctx, drv, sb, rel, data); err != nil {
		return "", err
	}
	return guestPath, nil
}

func writeGuestBinary(ctx context.Context, drv driver.SandboxDriver, sb *model.Sandbox, rel string, data []byte) error {
	if err := runGuest(ctx, drv, sb, "mkdir -p uploads"); err != nil {
		return err
	}
	tmp := "uploads/.uploading.b64"
	if err := runGuest(ctx, drv, sb, "rm -f "+shQuote(tmp)); err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	const chunk = 48000
	for i := 0; i < len(encoded); i += chunk {
		end := i + chunk
		if end > len(encoded) {
			end = len(encoded)
		}
		op := ">"
		if i > 0 {
			op = ">>"
		}
		cmd := fmt.Sprintf("printf '%%s' '%s' %s %s", encoded[i:end], op, shQuote(tmp))
		if err := runGuest(ctx, drv, sb, cmd); err != nil {
			return err
		}
	}
	cmd := fmt.Sprintf("base64 -d %s > %s && rm -f %s", shQuote(tmp), shQuote(rel), shQuote(tmp))
	return runGuest(ctx, drv, sb, cmd)
}

func runGuest(ctx context.Context, drv driver.SandboxDriver, sb *model.Sandbox, cmd string) error {
	res, err := drv.Exec(ctx, sb, model.ExecRequest{Cmd: cmd, TimeoutSec: 60})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Stdout)
		}
		if msg == "" {
			msg = "附件没有放进云电脑"
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

func safeUploadName(name string) string {
	base := path.Base(strings.ReplaceAll(name, "\\", "/"))
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		return ""
	}
	var b strings.Builder
	for _, r := range base {
		if r < 32 || r == '/' || r == '\\' {
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > 120 {
		runes := []rune(out)
		out = string(runes[:120])
	}
	return out
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
