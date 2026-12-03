package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/jiwei/agent-sandbox/internal/model"
)

// StartInfo holds runtime endpoints returned after starting or resuming a sandbox.
type StartInfo struct {
	PID      int
	AgentURL string
	VNCPort  int
	QMPSock  string
	DiskPath string
}

// SandboxDriver abstracts the virtualization backend (QEMU, Firecracker, Mock).
type SandboxDriver interface {
	Name() string
	EnsureDisk(ctx context.Context, userID string) (string, error)
	Start(ctx context.Context, sb *model.Sandbox, slot int, loadSnapshotTag string) (*StartInfo, error)
	// Pause freezes the guest CPU while keeping the process and RAM. Resume is milliseconds.
	Pause(ctx context.Context, sb *model.Sandbox) error
	Resume(ctx context.Context, sb *model.Sandbox) error
	Suspend(ctx context.Context, sb *model.Sandbox, snapshotTag string) error
	Stop(ctx context.Context, sb *model.Sandbox) error
	Exec(ctx context.Context, sb *model.Sandbox, req model.ExecRequest) (*model.ExecResult, error)
	ReadFile(ctx context.Context, sb *model.Sandbox, req model.FileReadRequest) (*model.FileReadResult, error)
	WriteFile(ctx context.Context, sb *model.Sandbox, req model.FileWriteRequest) error
	ListFiles(ctx context.Context, sb *model.Sandbox, dir string) ([]model.FileEntry, error)
	BrowserAction(ctx context.Context, sb *model.Sandbox, req model.BrowserActionRequest) (*model.BrowserActionResult, error)
	GetScreenshot(ctx context.Context, sb *model.Sandbox) ([]byte, error)
}

// GuestHTTPClient talks to the guest-agent HTTP daemon running inside a VM.
type GuestHTTPClient struct {
	http *http.Client
}

// NewGuestHTTPClient returns an HTTP client configured for guest-agent calls.
func NewGuestHTTPClient() *GuestHTTPClient {
	return &GuestHTTPClient{
		http: &http.Client{Timeout: 60 * time.Second},
	}
}

func (g *GuestHTTPClient) WaitReady(ctx context.Context, baseURL string) error {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/health", nil)
		if err == nil {
			resp, err := g.http.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
			}
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("guest agent %s not ready: %w", baseURL, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (g *GuestHTTPClient) SyncTime(ctx context.Context, baseURL string) error {
	return g.postJSON(ctx, baseURL+"/time/sync", map[string]int64{
		"unix_nano": time.Now().UnixNano(),
	}, nil)
}

func (g *GuestHTTPClient) Exec(ctx context.Context, baseURL string, req model.ExecRequest) (*model.ExecResult, error) {
	var res model.ExecResult
	if err := g.postJSON(ctx, baseURL+"/exec", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (g *GuestHTTPClient) ReadFile(ctx context.Context, baseURL string, req model.FileReadRequest) (*model.FileReadResult, error) {
	var res model.FileReadResult
	if err := g.postJSON(ctx, baseURL+"/files/read", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (g *GuestHTTPClient) WriteFile(ctx context.Context, baseURL string, req model.FileWriteRequest) error {
	return g.postJSON(ctx, baseURL+"/files/write", req, nil)
}

func (g *GuestHTTPClient) ListFiles(ctx context.Context, baseURL, dir string) ([]model.FileEntry, error) {
	u := fmt.Sprintf("%s/files/list?path=%s", baseURL, url.QueryEscape(dir))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := g.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("guest list files %d: %s", resp.StatusCode, string(body))
	}
	var out struct {
		Entries []model.FileEntry `json:"entries"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Entries, nil
}

func (g *GuestHTTPClient) BrowserAction(ctx context.Context, baseURL string, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	var res model.BrowserActionResult
	if err := g.postJSON(ctx, baseURL+"/browser/action", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (g *GuestHTTPClient) Screenshot(ctx context.Context, baseURL string) ([]byte, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/screenshot", nil)
	if err != nil {
		return nil, err
	}
	resp, err := g.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("guest screenshot %d: %s", resp.StatusCode, string(body))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
}

func (g *GuestHTTPClient) postJSON(ctx context.Context, target string, payload any, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := g.http.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("guest %s status %d: %s", target, resp.StatusCode, string(body))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
