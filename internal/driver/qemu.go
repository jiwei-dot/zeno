package driver

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/qmp"
)

// QEMUDriver manages per-user qcow2 VMs with KVM, virtio devices, QMP snapshots, and VNC.
type QEMUDriver struct {
	cfg   config.Config
	guest *GuestHTTPClient

	mu    sync.Mutex
	procs map[string]*exec.Cmd
}

// NewQEMUDriver creates a QEMU/KVM-backed sandbox driver.
func NewQEMUDriver(cfg config.Config) *QEMUDriver {
	return &QEMUDriver{
		cfg:   cfg,
		guest: NewGuestHTTPClient(),
		procs: make(map[string]*exec.Cmd),
	}
}

func (d *QEMUDriver) Name() string { return "qemu" }

func (d *QEMUDriver) EnsureDisk(ctx context.Context, userID string) (string, error) {
	diskDir := filepath.Join(d.cfg.DataDir, "disks")
	if err := os.MkdirAll(diskDir, 0o755); err != nil {
		return "", err
	}
	diskPath := filepath.Join(diskDir, userID+".qcow2")
	if _, err := os.Stat(diskPath); err == nil {
		return diskPath, nil
	}
	if _, err := os.Stat(d.cfg.BaseImage); err != nil {
		return "", fmt.Errorf("base image not found at %s (run scripts/build-guest-image.sh first): %w", d.cfg.BaseImage, err)
	}

	cmd := exec.CommandContext(ctx, "qemu-img", "create",
		"-f", "qcow2",
		"-b", d.cfg.BaseImage,
		"-F", "qcow2",
		diskPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("qemu-img create %s: %w (%s)", diskPath, err, string(out))
	}
	return diskPath, nil
}

func (d *QEMUDriver) Start(ctx context.Context, sb *model.Sandbox, slot int, loadSnapshotTag string) (*StartInfo, error) {
	diskPath, err := d.EnsureDisk(ctx, sb.UserID)
	if err != nil {
		return nil, err
	}

	runDir := filepath.Join(d.cfg.DataDir, "run", sb.UserID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return nil, err
	}

	qmpSock := filepath.Join(runDir, "qmp.sock")
	pidFile := filepath.Join(runDir, "qemu.pid")
	cleanupOrphanQEMU(pidFile, "sandbox-"+sb.UserID)
	_ = os.Remove(qmpSock)

	agentPort := d.cfg.BaseAgentPort + slot
	vncPort := d.cfg.BaseVNCPort + slot
	vncDisplay := vncPort - 5900
	if vncDisplay < 0 {
		return nil, fmt.Errorf("invalid vnc port %d (must be >= 5900)", vncPort)
	}

	args := []string{
		"-name", "sandbox-" + sb.UserID,
		"-m", strconv.Itoa(d.cfg.MemoryMB),
		"-smp", strconv.Itoa(d.cfg.VCPUs),
		"-drive", fmt.Sprintf("file=%s,if=virtio,format=qcow2,cache=writeback,aio=threads", diskPath),
		"-netdev", fmt.Sprintf("user,id=net0,hostfwd=tcp:127.0.0.1:%d-:18080", agentPort),
		"-device", "virtio-net-pci,netdev=net0",
		"-device", "virtio-rng-pci",
		"-usb", "-device", "usb-tablet",
		"-vga", "virtio",
		"-vnc", fmt.Sprintf("127.0.0.1:%d", vncDisplay),
		"-qmp", fmt.Sprintf("unix:%s,server,nowait", qmpSock),
		"-display", "none",
		"-serial", "file:" + filepath.Join(runDir, "serial.log"),
	}

	if d.cfg.EnableKVM {
		args = append(args, "-enable-kvm", "-cpu", "host")
	}
	if d.cfg.EnableBalloon {
		args = append(args, "-device", "virtio-balloon-pci,id=balloon0")
	}
	if loadSnapshotTag != "" {
		args = append(args, "-loadvm", loadSnapshotTag)
	}

	logFile, err := os.OpenFile(filepath.Join(runDir, "qemu.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}

	cmd := exec.Command("qemu-system-x86_64", args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start qemu: %w", err)
	}
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644)

	d.mu.Lock()
	d.procs[sb.UserID] = cmd
	d.mu.Unlock()

	go func() {
		_ = cmd.Wait()
		_ = logFile.Close()
		_ = os.Remove(pidFile)
		d.mu.Lock()
		if d.procs[sb.UserID] == cmd {
			delete(d.procs, sb.UserID)
		}
		d.mu.Unlock()
	}()

	// Wait for QMP socket to appear.
	if err := waitFile(ctx, qmpSock, 10*time.Second); err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("wait qmp socket: %w", err)
	}

	if loadSnapshotTag != "" {
		// Ensure VM resumes execution if snapshot was captured while stopped.
		if client, err := qmp.Dial(ctx, qmpSock); err == nil {
			_, _ = client.Execute(ctx, "cont", nil)
			_ = client.Close()
		}
	}

	agentURL := fmt.Sprintf("http://127.0.0.1:%d", agentPort)
	readyCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := d.guest.WaitReady(readyCtx, agentURL); err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}

	if loadSnapshotTag != "" {
		// Prevent TLS/HTTPS failures caused by suspended VM clock drift.
		_ = d.guest.SyncTime(ctx, agentURL)
	}

	return &StartInfo{
		PID:      cmd.Process.Pid,
		AgentURL: agentURL,
		VNCPort:  vncPort,
		QMPSock:  qmpSock,
		DiskPath: diskPath,
	}, nil
}

func (d *QEMUDriver) Pause(ctx context.Context, sb *model.Sandbox) error {
	if sb.QMPSock == "" {
		return fmt.Errorf("sandbox %s has no QMP socket", sb.UserID)
	}
	client, err := qmp.Dial(ctx, sb.QMPSock)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.Stop(ctx); err != nil {
		return fmt.Errorf("qmp stop: %w", err)
	}
	return nil
}

func (d *QEMUDriver) Resume(ctx context.Context, sb *model.Sandbox) error {
	if sb.QMPSock == "" {
		return fmt.Errorf("sandbox %s has no QMP socket", sb.UserID)
	}
	client, err := qmp.Dial(ctx, sb.QMPSock)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.Continue(ctx); err != nil {
		return fmt.Errorf("qmp cont: %w", err)
	}
	return nil
}

func (d *QEMUDriver) Suspend(ctx context.Context, sb *model.Sandbox, snapshotTag string) error {
	if sb.QMPSock == "" {
		return fmt.Errorf("sandbox %s has no QMP socket", sb.UserID)
	}
	client, err := qmp.Dial(ctx, sb.QMPSock)
	if err != nil {
		return err
	}
	defer client.Close()

	if err := client.SaveVM(ctx, snapshotTag); err != nil {
		return fmt.Errorf("savevm %s: %w", snapshotTag, err)
	}
	_ = client.Quit(ctx)
	d.waitExit(sb.UserID, 5*time.Second)
	return nil
}

func (d *QEMUDriver) Stop(ctx context.Context, sb *model.Sandbox) error {
	if sb.QMPSock != "" {
		if client, err := qmp.Dial(ctx, sb.QMPSock); err == nil {
			_ = client.Quit(ctx)
			_ = client.Close()
		}
	}
	d.mu.Lock()
	cmd := d.procs[sb.UserID]
	d.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		if !d.waitExit(sb.UserID, 3*time.Second) {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			if !d.waitExit(sb.UserID, 2*time.Second) {
				_ = cmd.Process.Kill()
			}
		}
	}
	return nil
}

func (d *QEMUDriver) Exec(ctx context.Context, sb *model.Sandbox, req model.ExecRequest) (*model.ExecResult, error) {
	return d.guest.Exec(ctx, sb.AgentURL, req)
}

func (d *QEMUDriver) ReadFile(ctx context.Context, sb *model.Sandbox, req model.FileReadRequest) (*model.FileReadResult, error) {
	return d.guest.ReadFile(ctx, sb.AgentURL, req)
}

func (d *QEMUDriver) WriteFile(ctx context.Context, sb *model.Sandbox, req model.FileWriteRequest) error {
	return d.guest.WriteFile(ctx, sb.AgentURL, req)
}

func (d *QEMUDriver) ListFiles(ctx context.Context, sb *model.Sandbox, dir string) ([]model.FileEntry, error) {
	return d.guest.ListFiles(ctx, sb.AgentURL, dir)
}

func (d *QEMUDriver) BrowserAction(ctx context.Context, sb *model.Sandbox, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	return d.guest.BrowserAction(ctx, sb.AgentURL, req)
}

func (d *QEMUDriver) GetScreenshot(ctx context.Context, sb *model.Sandbox) ([]byte, error) {
	return d.guest.Screenshot(ctx, sb.AgentURL)
}

func (d *QEMUDriver) waitExit(userID string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		_, alive := d.procs[userID]
		d.mu.Unlock()
		if !alive {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func waitFile(ctx context.Context, path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return fmt.Errorf("timeout waiting for %s", path)
}

// cleanupOrphanQEMU terminates a leftover QEMU process from an unclean host restart
// only if its /proc/<pid>/cmdline explicitly matches this sandbox VM name.
func cleanupOrphanQEMU(pidFile, expectedName string) {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		_ = os.Remove(pidFile)
		return
	}
	cmdlineBytes, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || !strings.Contains(string(cmdlineBytes), expectedName) {
		_ = os.Remove(pidFile)
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for i := 0; i < 20; i++ {
		if err := syscall.Kill(pid, 0); err != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		time.Sleep(200 * time.Millisecond)
	}
	_ = os.Remove(pidFile)
}
