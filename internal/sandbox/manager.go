package sandbox

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/store"
)

// Manager owns the two-tier persistence lifecycle of each user's Cloud Computer container:
//   - Running <-> Paused (docker pause/unpause: ~20-50ms RAM resume within MaxWarmSandboxes)
//   - Paused  -> Stopped (docker stop: frees 100% RAM while preserving container disk + /workspace + /home/ubuntu)
//   - Reset   -> recreates container from latest DesktopImage while preserving /workspace + /home/ubuntu
type Manager struct {
	cfg config.Config
	st  *store.Store
	rt  Runtime
	bus *events.Bus

	mu         sync.Mutex
	locks      map[string]*userSync
	activeExec map[string]int
	watchers   map[string]int
}

type userSync struct {
	lifecycle sync.Mutex
	desktop   sync.Mutex
}

func NewManager(cfg config.Config, st *store.Store, rt Runtime, bus *events.Bus) *Manager {
	return &Manager{
		cfg:        cfg,
		st:         st,
		rt:         rt,
		bus:        bus,
		locks:      make(map[string]*userSync),
		activeExec: make(map[string]int),
		watchers:   make(map[string]int),
	}
}

func (m *Manager) syncFor(userID string) *userSync {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.locks[userID]
	if !ok {
		u = &userSync{}
		m.locks[userID] = u
	}
	return u
}

// BeginWatch pins a user's sandbox against idle freezing while a VNC client is attached.
func (m *Manager) BeginWatch(userID string) {
	m.mu.Lock()
	m.watchers[userID]++
	m.mu.Unlock()
}

func (m *Manager) EndWatch(userID string) {
	m.mu.Lock()
	m.watchers[userID]--
	if m.watchers[userID] <= 0 {
		delete(m.watchers, userID)
	}
	m.mu.Unlock()
}

func (m *Manager) isPinned(userID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeExec[userID] > 0 || m.watchers[userID] > 0
}

func (m *Manager) Status(ctx context.Context, user model.User) (model.Sandbox, error) {
	sb, err := m.ensureRecord(user)
	if err != nil {
		return model.Sandbox{}, err
	}
	live, err := m.rt.Inspect(ctx, sb.ContainerName)
	if err == nil {
		sb.State = live.State
		if live.AgentPort > 0 {
			sb.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", live.AgentPort)
		} else {
			sb.AgentURL = ""
		}
		sb.VNCPort = live.VNCPort
		_ = m.st.UpsertSandbox(sb)
	}
	return sb, nil
}

// Wake brings the user's cloud computer to Running state:
//   - Running: instant ("hot", 0ms)
//   - Paused:  docker unpause ("memory", ~20-50ms)
//   - Stopped (existing container): docker start ("disk", preserves installed packages + disk)
//   - Missing: docker run ("cold", mounts persistent /workspace and /home/ubuntu)
func (m *Manager) Wake(ctx context.Context, user model.User) (model.Sandbox, error) {
	us := m.syncFor(user.ID)
	us.lifecycle.Lock()
	defer us.lifecycle.Unlock()

	sb, err := m.ensureRecord(user)
	if err != nil {
		return model.Sandbox{}, err
	}

	live, err := m.rt.Inspect(ctx, sb.ContainerName)
	if err != nil {
		return m.recordError(sb, err)
	}

	switch live.State {
	case model.StateRunning:
		sb.State = model.StateRunning
		sb.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", live.AgentPort)
		sb.VNCPort = live.VNCPort
		sb.LastResumeTier = "hot"
		sb.LastResumeMs = 0
		sb.LastActiveAt = time.Now()
		sb.LastError = ""
		_ = m.st.UpsertSandbox(sb)
		return sb, nil

	case model.StatePaused:
		started := time.Now()
		if err := m.rt.Unpause(ctx, sb.ContainerName); err == nil {
			_ = m.rt.SyncTime(ctx, fmt.Sprintf("http://127.0.0.1:%d", live.AgentPort))
			sb.State = model.StateRunning
			sb.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", live.AgentPort)
			sb.VNCPort = live.VNCPort
			sb.LastResumeTier = "memory"
			sb.LastResumeMs = time.Since(started).Milliseconds()
			sb.LastActiveAt = time.Now()
			sb.LastError = ""
			_ = m.st.UpsertSandbox(sb)
			m.publishState(sb)
			return sb, nil
		}
	}

	// Entering RAM from Stopped/Missing: enforce MaxWarmSandboxes by stopping LRU paused containers.
	m.evictIfOverBudget(ctx, user.ID)

	started := time.Now()
	if live.Exists {
		agentPort, vncPort, err := m.rt.StartExisting(ctx, sb.ContainerName)
		if err == nil {
			sb.State = model.StateRunning
			sb.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", agentPort)
			sb.VNCPort = vncPort
			sb.LastResumeTier = "disk"
			sb.LastResumeMs = time.Since(started).Milliseconds()
			sb.LastActiveAt = time.Now()
			sb.LastError = ""
			_ = m.st.UpsertSandbox(sb)
			m.publishState(sb)
			return sb, nil
		}
	}

	homeDir := m.homeDirFor(user.Username)
	agentPort, vncPort, err := m.rt.CreateAndStart(ctx, sb.ContainerName, sb.WorkspaceDir, homeDir)
	if err != nil {
		return m.recordError(sb, err)
	}
	sb.State = model.StateRunning
	sb.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", agentPort)
	sb.VNCPort = vncPort
	sb.LastResumeTier = "cold"
	sb.LastResumeMs = time.Since(started).Milliseconds()
	sb.LastActiveAt = time.Now()
	sb.LastError = ""
	_ = m.st.UpsertSandbox(sb)
	m.publishState(sb)
	return sb, nil
}

// Freeze pauses a running cloud computer container in memory for millisecond resume.
func (m *Manager) Freeze(ctx context.Context, user model.User) (model.Sandbox, error) {
	us := m.syncFor(user.ID)
	us.lifecycle.Lock()
	defer us.lifecycle.Unlock()

	sb, err := m.ensureRecord(user)
	if err != nil {
		return model.Sandbox{}, err
	}
	live, err := m.rt.Inspect(ctx, sb.ContainerName)
	if err != nil {
		return m.recordError(sb, err)
	}
	if live.State != model.StateRunning {
		sb.State = live.State
		_ = m.st.UpsertSandbox(sb)
		return sb, nil
	}
	if err := m.rt.Pause(ctx, sb.ContainerName); err != nil {
		return m.recordError(sb, err)
	}
	sb.State = model.StatePaused
	sb.AgentURL = fmt.Sprintf("http://127.0.0.1:%d", live.AgentPort)
	sb.VNCPort = live.VNCPort
	sb.LastError = ""
	_ = m.st.UpsertSandbox(sb)
	m.publishState(sb)
	return sb, nil
}

// Stop powers off the container to free 100% of RAM while preserving the entire container
// filesystem layer + /workspace + /home/ubuntu on disk.
func (m *Manager) Stop(ctx context.Context, user model.User) (model.Sandbox, error) {
	us := m.syncFor(user.ID)
	us.lifecycle.Lock()
	defer us.lifecycle.Unlock()

	sb, err := m.ensureRecord(user)
	if err != nil {
		return model.Sandbox{}, err
	}
	if err := m.rt.Stop(ctx, sb.ContainerName); err != nil {
		return m.recordError(sb, err)
	}
	sb.State = model.StateStopped
	sb.AgentURL = ""
	sb.VNCPort = 0
	sb.TakeoverActive = false
	sb.LastError = ""
	_ = m.st.UpsertSandbox(sb)
	m.publishState(sb)
	return sb, nil
}

// Reset removes the container so the next Wake builds a fresh container from DesktopImage,
// while preserving the user's persistent /workspace and /home/ubuntu directories on disk.
func (m *Manager) Reset(ctx context.Context, user model.User) (model.Sandbox, error) {
	us := m.syncFor(user.ID)
	us.lifecycle.Lock()
	defer us.lifecycle.Unlock()

	sb, err := m.ensureRecord(user)
	if err != nil {
		return model.Sandbox{}, err
	}
	if err := m.rt.Remove(ctx, sb.ContainerName); err != nil {
		return m.recordError(sb, err)
	}
	sb.State = model.StateStopped
	sb.AgentURL = ""
	sb.VNCPort = 0
	sb.TakeoverActive = false
	sb.LastError = ""
	_ = m.st.UpsertSandbox(sb)
	m.publishState(sb)
	return sb, nil
}

// SetTakeover toggles human takeover mode (which prevents idle freezing while active).
func (m *Manager) SetTakeover(ctx context.Context, user model.User, active bool) (model.Sandbox, error) {
	sb, err := m.Wake(ctx, user)
	if err != nil && active {
		return model.Sandbox{}, err
	}
	if err != nil {
		sb, err = m.ensureRecord(user)
		if err != nil {
			return model.Sandbox{}, err
		}
	}
	sb.TakeoverActive = active
	sb.LastActiveAt = time.Now()
	_ = m.st.UpsertSandbox(sb)
	m.publishState(sb)
	return sb, nil
}

// WithDesktop acquires exclusive desktop access for user, waking the sandbox if needed,
// and keeps it pinned against idle freezing while fn runs.
func (m *Manager) WithDesktop(ctx context.Context, user model.User, fn func(agentURL string) error) error {
	us := m.syncFor(user.ID)
	us.desktop.Lock()
	defer us.desktop.Unlock()

	m.mu.Lock()
	m.activeExec[user.ID]++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.activeExec[user.ID]--
		if m.activeExec[user.ID] <= 0 {
			delete(m.activeExec, user.ID)
		}
		m.mu.Unlock()
	}()

	sb, err := m.Wake(ctx, user)
	if err != nil {
		return err
	}
	if err := fn(sb.AgentURL); err != nil {
		return err
	}
	sb.LastActiveAt = time.Now()
	_ = m.st.UpsertSandbox(sb)
	return nil
}

func (m *Manager) evictIfOverBudget(ctx context.Context, incomingUserID string) {
	limit := m.cfg.MaxWarmSandboxes
	if limit <= 0 {
		return
	}
	users, err := m.st.ListUsers()
	if err != nil {
		return
	}
	type candidate struct {
		user model.User
		sb   model.Sandbox
	}
	warmCount := 0
	var paused []candidate
	for _, u := range users {
		if u.ID == incomingUserID {
			continue
		}
		sb, err := m.st.GetSandbox(u.ID)
		if err != nil {
			continue
		}
		if sb.State == model.StateRunning || sb.State == model.StatePaused {
			warmCount++
			if sb.State == model.StatePaused && !m.isPinned(u.ID) {
				paused = append(paused, candidate{user: u, sb: sb})
			}
		}
	}
	if warmCount < limit || len(paused) == 0 {
		return
	}
	sort.Slice(paused, func(i, j int) bool {
		return paused[i].sb.LastActiveAt.Before(paused[j].sb.LastActiveAt)
	})
	need := warmCount - limit + 1
	for i := 0; i < need && i < len(paused); i++ {
		_, _ = m.Stop(ctx, paused[i].user)
	}
}

// StartReaper runs two-tier idle reclamation:
//  1. Running idle >= IdleFreeze -> Freeze (docker pause, ms resume)
//  2. Paused  idle >= IdleStop   -> Stop   (docker stop, 0 RAM, disk preserved)
func (m *Manager) StartReaper(ctx context.Context) {
	if m.cfg.IdleFreeze <= 0 && m.cfg.IdleStop <= 0 {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.reapIdle(ctx)
			}
		}
	}()
}

func (m *Manager) reapIdle(ctx context.Context) {
	users, err := m.st.ListUsers()
	if err != nil {
		return
	}
	now := time.Now()
	for _, u := range users {
		if m.isPinned(u.ID) {
			continue
		}
		sb, err := m.st.GetSandbox(u.ID)
		if err != nil || sb.TakeoverActive {
			continue
		}
		idle := now.Sub(sb.LastActiveAt)
		switch sb.State {
		case model.StateRunning:
			if m.cfg.IdleFreeze > 0 && idle >= m.cfg.IdleFreeze {
				_, _ = m.Freeze(ctx, u)
			}
		case model.StatePaused:
			if m.cfg.IdleStop > 0 && idle >= m.cfg.IdleStop {
				_, _ = m.Stop(ctx, u)
			}
		}
	}
}

// Shutdown freezes active containers cleanly on graceful SIGTERM (preserving RAM if Docker stays up).
func (m *Manager) Shutdown(ctx context.Context) {
	users, err := m.st.ListUsers()
	if err != nil {
		return
	}
	for _, u := range users {
		sb, err := m.st.GetSandbox(u.ID)
		if err == nil && sb.State == model.StateRunning {
			_, _ = m.Freeze(ctx, u)
		}
	}
}

// Direct guest operations wrapped with WithDesktop:

func (m *Manager) Exec(ctx context.Context, user model.User, req model.ExecRequest) (*model.ExecResult, error) {
	var out *model.ExecResult
	err := m.WithDesktop(ctx, user, func(agentURL string) error {
		var err error
		out, err = m.rt.Exec(ctx, agentURL, req)
		return err
	})
	return out, err
}

func (m *Manager) ReadFile(ctx context.Context, user model.User, req model.FileReadRequest) (*model.FileReadResult, error) {
	var out *model.FileReadResult
	err := m.WithDesktop(ctx, user, func(agentURL string) error {
		var err error
		out, err = m.rt.ReadFile(ctx, agentURL, req)
		return err
	})
	return out, err
}

func (m *Manager) WriteFile(ctx context.Context, user model.User, req model.FileWriteRequest) error {
	return m.WithDesktop(ctx, user, func(agentURL string) error {
		return m.rt.WriteFile(ctx, agentURL, req)
	})
}

func (m *Manager) ListFiles(ctx context.Context, user model.User, dir string) ([]model.FileEntry, error) {
	var out []model.FileEntry
	err := m.WithDesktop(ctx, user, func(agentURL string) error {
		var err error
		out, err = m.rt.ListFiles(ctx, agentURL, dir)
		return err
	})
	return out, err
}

func (m *Manager) BrowserAction(ctx context.Context, user model.User, req model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	var out *model.BrowserActionResult
	err := m.WithDesktop(ctx, user, func(agentURL string) error {
		var err error
		out, err = m.rt.BrowserAction(ctx, agentURL, req)
		return err
	})
	return out, err
}

func (m *Manager) DesktopAction(ctx context.Context, user model.User, req model.DesktopActionRequest) (*model.DesktopActionResult, error) {
	var out *model.DesktopActionResult
	err := m.WithDesktop(ctx, user, func(agentURL string) error {
		var err error
		out, err = m.rt.DesktopAction(ctx, agentURL, req)
		return err
	})
	return out, err
}

func (m *Manager) Screenshot(ctx context.Context, user model.User) ([]byte, error) {
	var out []byte
	err := m.WithDesktop(ctx, user, func(agentURL string) error {
		var err error
		out, err = m.rt.Screenshot(ctx, agentURL)
		return err
	})
	return out, err
}

func (m *Manager) homeDirFor(username string) string {
	return filepath.Join(m.cfg.DataDir, "users", username, "home")
}

func (m *Manager) ensureRecord(user model.User) (model.Sandbox, error) {
	sb, err := m.st.GetSandbox(user.ID)
	if err == nil {
		return sb, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return model.Sandbox{}, err
	}
	sb = model.Sandbox{
		UserID:        user.ID,
		ContainerName: "zeno-desktop-" + user.Username,
		WorkspaceDir:  filepath.Join(m.cfg.DataDir, "users", user.Username, "workspace"),
		State:         model.StateStopped,
		LastActiveAt:  time.Now(),
	}
	if err := m.st.UpsertSandbox(sb); err != nil {
		return model.Sandbox{}, err
	}
	return sb, nil
}

func (m *Manager) recordError(sb model.Sandbox, err error) (model.Sandbox, error) {
	sb.LastError = err.Error()
	_ = m.st.UpsertSandbox(sb)
	m.publishState(sb)
	return sb, err
}

func (m *Manager) publishState(sb model.Sandbox) {
	if m.bus == nil {
		return
	}
	m.bus.Publish(events.Event{
		Type:    "sandbox_state",
		UserID:  sb.UserID,
		Payload: sb,
	})
}
