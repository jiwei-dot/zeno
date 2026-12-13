package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
)

// ContainerStatus reports live Docker state and bound loopback ports.
type ContainerStatus struct {
	Exists    bool
	State     model.SandboxState
	AgentPort int
	VNCPort   int
}

// Runtime abstracts Docker + guest-agent operations for clean unit testing.
type Runtime interface {
	Inspect(ctx context.Context, name string) (ContainerStatus, error)
	CreateAndStart(ctx context.Context, name, workspaceDir, homeDir string) (agentPort, vncPort int, err error)
	StartExisting(ctx context.Context, name string) (agentPort, vncPort int, err error)
	Pause(ctx context.Context, name string) error
	Unpause(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Remove(ctx context.Context, name string) error
	WaitReady(ctx context.Context, agentURL string) error
	SyncTime(ctx context.Context, agentURL string) error
	Exec(ctx context.Context, agentURL string, req model.ExecRequest) (*model.ExecResult, error)
	ReadFile(ctx context.Context, agentURL string, req model.FileReadRequest) (*model.FileReadResult, error)
	WriteFile(ctx context.Context, agentURL string, req model.FileWriteRequest) error
	ListFiles(ctx context.Context, agentURL, dir string) ([]model.FileEntry, error)
	BrowserAction(ctx context.Context, agentURL string, req model.BrowserActionRequest) (*model.BrowserActionResult, error)
	DesktopAction(ctx context.Context, agentURL string, req model.DesktopActionRequest) (*model.DesktopActionResult, error)
	Screenshot(ctx context.Context, agentURL string) ([]byte, error)
}

// DockerRuntime implements Runtime against local Docker and guest-agent HTTP.
type DockerRuntime struct {
	cfg  config.Config
	http *http.Client
}

func NewDockerRuntime(cfg config.Config) *DockerRuntime {
	return &DockerRuntime{
		cfg:  cfg,
		http: &http.Client{Timeout: 60 * time.Second},
	}
}

func (d *DockerRuntime) Inspect(ctx context.Context, name string) (ContainerStatus, error) {
	out, err := exec.CommandContext(
		ctx, "docker", "inspect",
		"--format", "{{.State.Status}}|{{.State.Paused}}|{{with (index .NetworkSettings.Ports \"18080/tcp\")}}{{(index . 0).HostPort}}{{end}}|{{with (index .NetworkSettings.Ports \"5900/tcp\")}}{{(index . 0).HostPort}}{{end}}",
		name,
	).CombinedOutput()
	if err != nil {
		txt := string(out)
		if strings.Contains(strings.ToLower(txt), "no such") {
			return ContainerStatus{Exists: false, State: model.StateStopped}, nil
		}
		return ContainerStatus{}, fmt.Errorf("docker inspect %s: %w (%s)", name, err, strings.TrimSpace(txt))
	}

	parts := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(parts) != 4 {
		return ContainerStatus{}, fmt.Errorf("unexpected inspect output: %q", string(out))
	}
	agentPort, _ := strconv.Atoi(parts[2])
	vncPort, _ := strconv.Atoi(parts[3])

	var state model.SandboxState
	switch {
	case parts[1] == "true" || parts[0] == "paused":
		state = model.StatePaused
	case parts[0] == "running":
		state = model.StateRunning
	default:
		state = model.StateStopped
	}
	return ContainerStatus{
		Exists:    true,
		State:     state,
		AgentPort: agentPort,
		VNCPort:   vncPort,
	}, nil
}

func (d *DockerRuntime) CreateAndStart(ctx context.Context, name, workspaceDir, homeDir string) (int, int, error) {
	if err := os.MkdirAll(workspaceDir, 0o777); err != nil {
		return 0, 0, err
	}
	if err := os.MkdirAll(homeDir, 0o777); err != nil {
		return 0, 0, err
	}
	readme := filepath.Join(workspaceDir, "README.txt")
	if _, err := os.Stat(readme); os.IsNotExist(err) {
		_ = os.WriteFile(readme, []byte("Zeno Cloud Computer Workspace\n"), 0o644)
	}
	_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()

	args := []string{
		"run", "-d",
		"--name", name,
		"--shm-size=512m",
		"-m", fmt.Sprintf("%dm", d.cfg.MemoryMB),
		"--cpus", d.cfg.CPUs,
		"-v", fmt.Sprintf("%s:/workspace", workspaceDir),
		"-v", fmt.Sprintf("%s:/home/ubuntu", homeDir),
		"-p", "127.0.0.1:0:18080",
		"-p", "127.0.0.1:0:5900",
		d.cfg.DesktopImage,
	}
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		return 0, 0, fmt.Errorf("docker run %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return d.waitPortsAndReady(ctx, name, true)
}

func (d *DockerRuntime) StartExisting(ctx context.Context, name string) (int, int, error) {
	if out, err := exec.CommandContext(ctx, "docker", "start", name).CombinedOutput(); err != nil {
		return 0, 0, fmt.Errorf("docker start %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return d.waitPortsAndReady(ctx, name, false)
}

func (d *DockerRuntime) waitPortsAndReady(ctx context.Context, name string, removeOnFail bool) (int, int, error) {
	st, err := d.Inspect(ctx, name)
	if err != nil {
		if removeOnFail {
			_ = d.Remove(context.Background(), name)
		}
		return 0, 0, err
	}
	if st.AgentPort == 0 || st.VNCPort == 0 {
		if removeOnFail {
			_ = d.Remove(context.Background(), name)
		}
		return 0, 0, fmt.Errorf("container %s did not expose agent/vnc ports", name)
	}

	agentURL := fmt.Sprintf("http://127.0.0.1:%d", st.AgentPort)
	readyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := d.WaitReady(readyCtx, agentURL); err != nil {
		if removeOnFail {
			_ = d.Remove(context.Background(), name)
		}
		return 0, 0, err
	}
	_ = d.SyncTime(readyCtx, agentURL)
	return st.AgentPort, st.VNCPort, nil
}

func (d *DockerRuntime) Pause(ctx context.Context, name string) error {
	if out, err := exec.CommandContext(ctx, "docker", "pause", name).CombinedOutput(); err != nil {
		return fmt.Errorf("docker pause %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerRuntime) Unpause(ctx context.Context, name string) error {
	if out, err := exec.CommandContext(ctx, "docker", "unpause", name).CombinedOutput(); err != nil {
		return fmt.Errorf("docker unpause %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerRuntime) Stop(ctx context.Context, name string) error {
	// Ensure paused containers can handle SIGTERM cleanly before stopping.
	_ = exec.CommandContext(ctx, "docker", "unpause", name).Run()
	if out, err := exec.CommandContext(ctx, "docker", "stop", "-t", "5", name).CombinedOutput(); err != nil {
		if strings.Contains(strings.ToLower(string(out)), "no such") {
			return nil
		}
		return fmt.Errorf("docker stop %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerRuntime) Remove(ctx context.Context, name string) error {
	if out, err := exec.CommandContext(ctx, "docker", "rm", "-f", name).CombinedOutput(); err != nil {
		if strings.Contains(strings.ToLower(string(out)), "no such") {
			return nil
		}
		return fmt.Errorf("docker rm %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerRuntime) WaitReady(ctx context.Context, agentURL string) error {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, agentURL+"/health", nil)
		if err == nil {
			resp, err := d.http.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("guest-agent %s not ready: %w", agentURL, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (d *DockerRuntime) SyncTime(ctx context.Context, agentURL string) error {
	return d.postJSON(ctx, agentURL+"/time/sync", map[string]int64{"unix_nano": time.Now().UnixNano()}, nil)
}

func (d *DockerRuntime) Exec(ctx context.Context, agentURL string, req model.ExecRequest) (*model.ExecResult, error) {
	var res model.ExecResult
	if err := d.postJSON(ctx, agentURL+"/exec", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (d *DockerRuntime) ReadFile(ctx context.Context, agentURL string, req model.FileReadRequest) (*model.FileReadResult, error) {
	var res model.FileReadResult
	if err := d.postJSON(ctx, agentURL+"/files/read", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (d *DockerRuntime) WriteFile(ctx context.Context, agentURL string, req model.FileWriteRequest) error {
	return d.postJSON(ctx, agentURL+"/files/write", req, nil)
}

func (d *DockerRuntime) ListFiles(ctx context.Context, agentURL, dir string) ([]model.FileEntry, error) {
	u := fmt.Sprintf("%s/files/list?path=%s", agentURL, url.QueryEscape(dir))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.http.Do(req)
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

func (d *DockerRuntime) BrowserAction(ctx context.Context, agentURL string, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	var res model.BrowserActionResult
	if err := d.postJSON(ctx, agentURL+"/browser/action", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (d *DockerRuntime) DesktopAction(ctx context.Context, agentURL string, req model.DesktopActionRequest) (*model.DesktopActionResult, error) {
	var res model.DesktopActionResult
	if err := d.postJSON(ctx, agentURL+"/desktop/action", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

func (d *DockerRuntime) Screenshot(ctx context.Context, agentURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, agentURL+"/screenshot", nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.http.Do(req)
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

func (d *DockerRuntime) postJSON(ctx context.Context, target string, payload, out any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.http.Do(req)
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
