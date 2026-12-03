package driver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
)

const DefaultDockerImage = "zeno-desktop:latest"

// DockerDriver runs each user's cloud computer in an isolated container with
// Xvfb + Openbox + Chromium + x11vnc + guest-agent, persisting /workspace on disk
// and committing container snapshots on suspend when slots are preempted.
type DockerDriver struct {
	cfg       config.Config
	baseImage string
	guest     *GuestHTTPClient
}

// NewDockerDriver creates a Docker-backed desktop sandbox driver.
func NewDockerDriver(cfg config.Config, image string) *DockerDriver {
	if image == "" {
		image = DefaultDockerImage
	}
	return &DockerDriver{
		cfg:       cfg,
		baseImage: image,
		guest:     NewGuestHTTPClient(),
	}
}

func (d *DockerDriver) Name() string { return "docker" }

func (d *DockerDriver) containerName(userID string) string {
	return "zeno-" + userID
}

func (d *DockerDriver) snapshotImage(userID, tag string) string {
	return fmt.Sprintf("zeno-snap-%s:%s", userID, tag)
}

func (d *DockerDriver) workspaceDir(userID string) string {
	return filepath.Join(d.cfg.DataDir, "workspaces", userID)
}

func (d *DockerDriver) EnsureDisk(_ context.Context, userID string) (string, error) {
	ws := d.workspaceDir(userID)
	if err := os.MkdirAll(ws, 0o777); err != nil {
		return "", err
	}
	readme := filepath.Join(ws, "README.txt")
	if _, err := os.Stat(readme); os.IsNotExist(err) {
		_ = os.WriteFile(readme, []byte(fmt.Sprintf("Cloud Computer Workspace for %s\n", userID)), 0o644)
	}
	return ws, nil
}

func (d *DockerDriver) Start(ctx context.Context, sb *model.Sandbox, slot int, loadSnapshotTag string) (*StartInfo, error) {
	ws, err := d.EnsureDisk(ctx, sb.UserID)
	if err != nil {
		return nil, err
	}

	name := d.containerName(sb.UserID)
	// Remove any leftover stopped container with the same name.
	_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()

	image := d.baseImage
	if loadSnapshotTag != "" {
		snap := d.snapshotImage(sb.UserID, loadSnapshotTag)
		if err := exec.CommandContext(ctx, "docker", "image", "inspect", snap).Run(); err == nil {
			image = snap
		}
	}

	agentPort := d.cfg.BaseAgentPort + slot
	vncPort := d.cfg.BaseVNCPort + slot

	args := []string{
		"run", "-d",
		"--name", name,
		"--shm-size=512m",
		"-m", fmt.Sprintf("%dm", d.cfg.MemoryMB),
		"-v", fmt.Sprintf("%s:/workspace", ws),
		"-p", fmt.Sprintf("127.0.0.1:%d:18080", agentPort),
		"-p", fmt.Sprintf("127.0.0.1:%d:5900", vncPort),
		image,
	}

	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker run %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}

	pidOut, _ := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Pid}}", name).Output()
	pid, _ := strconv.Atoi(strings.TrimSpace(string(pidOut)))

	agentURL := fmt.Sprintf("http://127.0.0.1:%d", agentPort)
	readyCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := d.guest.WaitReady(readyCtx, agentURL); err != nil {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		return nil, err
	}

	return &StartInfo{
		PID:      pid,
		AgentURL: agentURL,
		VNCPort:  vncPort,
		DiskPath: ws,
	}, nil
}

func (d *DockerDriver) Pause(ctx context.Context, sb *model.Sandbox) error {
	name := d.containerName(sb.UserID)
	if out, err := exec.CommandContext(ctx, "docker", "pause", name).CombinedOutput(); err != nil {
		return fmt.Errorf("docker pause %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerDriver) Resume(ctx context.Context, sb *model.Sandbox) error {
	name := d.containerName(sb.UserID)
	if out, err := exec.CommandContext(ctx, "docker", "unpause", name).CombinedOutput(); err != nil {
		return fmt.Errorf("docker unpause %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerDriver) Suspend(ctx context.Context, sb *model.Sandbox, snapshotTag string) error {
	name := d.containerName(sb.UserID)
	snap := d.snapshotImage(sb.UserID, snapshotTag)

	if out, err := exec.CommandContext(ctx, "docker", "commit", name, snap).CombinedOutput(); err != nil {
		return fmt.Errorf("docker commit %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.CommandContext(ctx, "docker", "rm", "-f", name).CombinedOutput(); err != nil {
		return fmt.Errorf("docker rm %s: %w (%s)", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d *DockerDriver) Stop(ctx context.Context, sb *model.Sandbox) error {
	name := d.containerName(sb.UserID)
	_ = exec.CommandContext(ctx, "docker", "rm", "-f", name).Run()
	return nil
}

func (d *DockerDriver) Exec(ctx context.Context, sb *model.Sandbox, req model.ExecRequest) (*model.ExecResult, error) {
	return d.guest.Exec(ctx, sb.AgentURL, req)
}

func (d *DockerDriver) ReadFile(ctx context.Context, sb *model.Sandbox, req model.FileReadRequest) (*model.FileReadResult, error) {
	return d.guest.ReadFile(ctx, sb.AgentURL, req)
}

func (d *DockerDriver) WriteFile(ctx context.Context, sb *model.Sandbox, req model.FileWriteRequest) error {
	return d.guest.WriteFile(ctx, sb.AgentURL, req)
}

func (d *DockerDriver) ListFiles(ctx context.Context, sb *model.Sandbox, dir string) ([]model.FileEntry, error) {
	return d.guest.ListFiles(ctx, sb.AgentURL, dir)
}

func (d *DockerDriver) BrowserAction(ctx context.Context, sb *model.Sandbox, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	return d.guest.BrowserAction(ctx, sb.AgentURL, req)
}

func (d *DockerDriver) GetScreenshot(ctx context.Context, sb *model.Sandbox) ([]byte, error) {
	return d.guest.Screenshot(ctx, sb.AgentURL)
}
