package scheduler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
)

const defaultSnapshotTag = "autosuspend"

// Scheduler manages finite VM memory slots across a larger pool of user sandboxes,
// evicting idle sandboxes to disk snapshots and transparently waking them on demand.
type Scheduler struct {
	cfg    config.Config
	driver driver.SandboxDriver
	bus    *events.Bus

	mu         sync.Mutex
	sandboxes  map[string]*model.Sandbox
	slots      []string // userID occupying slot i, "" if free
	thumbnails map[string]string
	queueDepth int
	wakeLocks  map[string]*sync.Mutex
	// quota reports the tenant id and concurrent slot cap for a user. maxSlots <= 0 means no tenant cap.
	quota func(userID string) (tenantID string, maxSlots int)
}

// New creates a Scheduler initialized with persisted metadata and default users.
func New(cfg config.Config, drv driver.SandboxDriver, bus *events.Bus) (*Scheduler, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, err
	}

	s := &Scheduler{
		cfg:        cfg,
		driver:     drv,
		bus:        bus,
		sandboxes:  make(map[string]*model.Sandbox),
		slots:      make([]string, cfg.MaxSlots),
		thumbnails: make(map[string]string),
		wakeLocks:  make(map[string]*sync.Mutex),
	}

	s.loadState()
	for _, u := range cfg.DefaultUsers {
		if _, exists := s.sandboxes[u]; !exists {
			s.ensureRecordLocked(u)
		}
	}
	s.saveStateLocked()
	return s, nil
}

// SetQuota installs a tenant slot cap. A non-positive max means the tenant is limited only by the host.
func (s *Scheduler) SetQuota(fn func(userID string) (tenantID string, maxSlots int)) {
	s.mu.Lock()
	s.quota = fn
	s.mu.Unlock()
}

// StartReaper runs a background loop that suspends idle sandboxes when IdleSuspend > 0.
func (s *Scheduler) StartReaper(ctx context.Context) {
	if s.cfg.IdleSuspend <= 0 {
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
				s.reapIdle(ctx)
			}
		}
	}()
}

func (s *Scheduler) reapIdle(ctx context.Context) {
	s.mu.Lock()
	var victims []string
	now := time.Now()
	for _, uid := range s.slots {
		if uid == "" {
			continue
		}
		sb := s.sandboxes[uid]
		if sb == nil || sb.State != model.StateRunning {
			continue
		}
		if sb.ActiveExecCount > 0 || sb.TakeoverActive {
			continue
		}
		if now.Sub(sb.LastActivityAt) >= s.cfg.IdleSuspend {
			victims = append(victims, uid)
		}
	}
	s.mu.Unlock()

	for _, uid := range victims {
		if s.cfg.FastPause {
			_ = s.Pause(ctx, uid, "idle freeze")
		} else {
			_ = s.Suspend(ctx, uid, "idle timeout")
		}
	}
}

// Snapshot returns current slot utilization and all sandbox records.
func (s *Scheduler) Snapshot() model.ClusterSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()

	used := 0
	list := make([]*model.Sandbox, 0, len(s.sandboxes))
	for _, uid := range s.slots {
		if uid != "" {
			used++
		}
	}
	for _, sb := range s.sandboxes {
		cp := *sb
		list = append(list, &cp)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UserID < list[j].UserID })

	return model.ClusterSnapshot{
		Driver:     s.driver.Name(),
		MaxSlots:   s.cfg.MaxSlots,
		UsedSlots:  used,
		QueueDepth: s.queueDepth,
		Sandboxes:  list,
	}
}

// EnsureUser creates a sandbox record if missing and returns a copy.
func (s *Scheduler) EnsureUser(userID string) *model.Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.ensureRecordLocked(userID)
	s.saveStateLocked()
	cp := *sb
	return &cp
}

func (s *Scheduler) ensureRecordLocked(userID string) *model.Sandbox {
	if sb, ok := s.sandboxes[userID]; ok {
		return sb
	}
	sb := &model.Sandbox{
		UserID:         userID,
		State:          model.StateStopped,
		Slot:           -1,
		DiskPath:       filepath.Join(s.cfg.DataDir, "disks", userID+".qcow2"),
		LastActivityAt: time.Now(),
	}
	s.sandboxes[userID] = sb
	return sb
}

func (s *Scheduler) userLock(userID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lk, ok := s.wakeLocks[userID]; ok {
		return lk
	}
	lk := &sync.Mutex{}
	s.wakeLocks[userID] = lk
	return lk
}

// Wake ensures the user's sandbox occupies an active memory slot (evicting LRU if needed).
// A memory-paused sandbox is continued in place; that path does not boot QEMU.
func (s *Scheduler) Wake(ctx context.Context, userID string) (*model.Sandbox, error) {
	lk := s.userLock(userID)
	lk.Lock()
	defer lk.Unlock()

	s.mu.Lock()
	sb := s.ensureRecordLocked(userID)
	if (sb.State == model.StateRunning || sb.State == model.StatePaused) && sb.Slot >= 0 && s.qemuDeadLocked(sb) {
		s.releaseSlotLocked(sb.Slot, userID)
		sb.Slot = -1
		sb.PID = 0
		sb.AgentURL = ""
		sb.VNCPort = 0
		sb.QMPSock = ""
		if sb.HasSnapshot && sb.SnapshotTag != "" {
			sb.State = model.StateSuspended
		} else {
			sb.State = model.StateStopped
		}
		s.saveStateLocked()
	}
	if sb.State == model.StateRunning && sb.Slot >= 0 {
		sb.LastActivityAt = time.Now()
		sb.ResumeTier = "hot"
		sb.LastResumeMs = 0
		cp := *sb
		s.mu.Unlock()
		return &cp, nil
	}
	if sb.State == model.StatePaused && sb.Slot >= 0 {
		cp := *sb
		s.mu.Unlock()
		started := time.Now()
		err := s.driver.Resume(ctx, &cp)
		elapsed := time.Since(started)
		if err == nil {
			s.mu.Lock()
			sb.State = model.StateRunning
			sb.LastActivityAt = time.Now()
			sb.LastResumeMs = elapsed.Milliseconds()
			sb.ResumeTier = "memory"
			sb.LastError = ""
			s.saveStateLocked()
			out := *sb
			s.mu.Unlock()
			s.publish(userID, "state_change", "", fmt.Sprintf("resumed from memory in %dms", out.LastResumeMs), out)
			return &out, nil
		}
		// Paused VM died or QMP socket broke: clean up the slot and fall through to cold/snapshot boot.
		_ = s.driver.Stop(ctx, &cp)
		s.mu.Lock()
		s.releaseSlotLocked(cp.Slot, userID)
		sb.Slot = -1
		sb.PID = 0
		sb.AgentURL = ""
		sb.VNCPort = 0
		sb.QMPSock = ""
		sb.LastError = err.Error()
		if sb.HasSnapshot && sb.SnapshotTag != "" {
			sb.State = model.StateSuspended
		} else {
			sb.State = model.StateStopped
		}
		s.saveStateLocked()
	}
	loadTag := ""
	if sb.State == model.StateSuspended && sb.HasSnapshot && sb.SnapshotTag != "" {
		loadTag = sb.SnapshotTag
	}
	sb.State = model.StateWaking
	sb.LastError = ""
	s.mu.Unlock()

	s.publish(userID, "state_change", "", fmt.Sprintf("waking sandbox (snapshot=%v)", loadTag != ""), nil)

	slot, err := s.acquireSlot(ctx, userID)
	if err != nil {
		s.mu.Lock()
		if loadTag != "" {
			sb.State = model.StateSuspended
		} else {
			sb.State = model.StateStopped
		}
		sb.LastError = err.Error()
		s.mu.Unlock()
		s.publish(userID, "state_change", "", "wake failed: "+err.Error(), nil)
		return nil, err
	}

	bootStarted := time.Now()
	info, err := s.driver.Start(ctx, sb, slot, loadTag)
	if err != nil && loadTag != "" {
		// Snapshot restore failed (e.g. host reboot or QEMU upgrade); preserve disk and fall back to cold boot.
		s.publish(userID, "state_change", "", "snapshot restore failed, falling back to clean boot", nil)
		s.mu.Lock()
		sb.HasSnapshot = false
		sb.SnapshotTag = ""
		s.saveStateLocked()
		s.mu.Unlock()
		loadTag = ""
		info, err = s.driver.Start(ctx, sb, slot, "")
	}
	if err != nil {
		s.releaseSlot(slot, userID)
		s.mu.Lock()
		if loadTag != "" {
			sb.State = model.StateSuspended
		} else {
			sb.State = model.StateStopped
		}
		sb.Slot = -1
		sb.LastError = err.Error()
		s.saveStateLocked()
		s.mu.Unlock()
		s.publish(userID, "state_change", "", "start failed: "+err.Error(), nil)
		return nil, err
	}

	s.mu.Lock()
	sb.State = model.StateRunning
	sb.Slot = slot
	sb.PID = info.PID
	sb.AgentURL = info.AgentURL
	sb.VNCPort = info.VNCPort
	sb.QMPSock = info.QMPSock
	sb.DiskPath = info.DiskPath
	sb.LastActivityAt = time.Now()
	sb.LastError = ""
	sb.LastResumeMs = time.Since(bootStarted).Milliseconds()
	if loadTag != "" {
		sb.ResumeTier = "disk"
	} else {
		sb.ResumeTier = "cold"
	}
	s.saveStateLocked()
	cp := *sb
	s.mu.Unlock()

	mode := "cold boot"
	if loadTag != "" {
		mode = "restored from snapshot"
	}
	s.publish(userID, "state_change", "", fmt.Sprintf("running on slot %d (%s, %dms)", slot, mode, cp.LastResumeMs), cp)
	return &cp, nil
}

// AcquireForExec guarantees the sandbox is running and protects it from eviction while a tool executes.
func (s *Scheduler) AcquireForExec(ctx context.Context, userID string) (*model.Sandbox, error) {
	sb, err := s.Wake(ctx, userID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	realSb := s.sandboxes[userID]
	realSb.ActiveExecCount++
	realSb.LastActivityAt = time.Now()
	cp := *realSb
	s.mu.Unlock()
	_ = sb
	return &cp, nil
}

// ReleaseExec decrements active tool execution count and updates activity time.
func (s *Scheduler) ReleaseExec(userID string) {
	s.mu.Lock()
	if sb, ok := s.sandboxes[userID]; ok {
		if sb.ActiveExecCount > 0 {
			sb.ActiveExecCount--
		}
		sb.LastActivityAt = time.Now()
	}
	s.mu.Unlock()
}

// Pause freezes a running sandbox in RAM so the next Wake is a millisecond continue.
func (s *Scheduler) Pause(ctx context.Context, userID, reason string) error {
	lk := s.userLock(userID)
	lk.Lock()
	defer lk.Unlock()

	s.mu.Lock()
	sb, ok := s.sandboxes[userID]
	if !ok || sb.State != model.StateRunning {
		s.mu.Unlock()
		return nil
	}
	if sb.ActiveExecCount > 0 {
		s.mu.Unlock()
		return fmt.Errorf("sandbox %s has active tool execution", userID)
	}
	if s.qemuDeadLocked(sb) {
		s.releaseSlotLocked(sb.Slot, userID)
		sb.Slot = -1
		sb.PID = 0
		sb.AgentURL = ""
		sb.VNCPort = 0
		sb.QMPSock = ""
		if sb.HasSnapshot && sb.SnapshotTag != "" {
			sb.State = model.StateSuspended
		} else {
			sb.State = model.StateStopped
		}
		s.saveStateLocked()
		s.mu.Unlock()
		return nil
	}
	cp := *sb
	s.mu.Unlock()

	if err := s.driver.Pause(ctx, &cp); err != nil {
		_ = s.driver.Stop(ctx, &cp)
		s.mu.Lock()
		if s.qemuDeadLocked(sb) || sb.PID == cp.PID {
			s.releaseSlotLocked(cp.Slot, userID)
			sb.Slot = -1
			sb.PID = 0
			sb.AgentURL = ""
			sb.VNCPort = 0
			sb.QMPSock = ""
			if sb.HasSnapshot && sb.SnapshotTag != "" {
				sb.State = model.StateSuspended
			} else {
				sb.State = model.StateStopped
			}
		}
		sb.LastError = err.Error()
		s.saveStateLocked()
		s.mu.Unlock()
		return err
	}

	s.mu.Lock()
	sb.State = model.StatePaused
	sb.LastError = ""
	s.saveStateLocked()
	out := *sb
	s.mu.Unlock()
	s.publish(userID, "state_change", "", "paused in memory ("+reason+")", out)
	return nil
}

// Suspend snapshots a running or memory-paused sandbox to disk and frees its memory slot.
func (s *Scheduler) Suspend(ctx context.Context, userID, reason string) error {
	lk := s.userLock(userID)
	lk.Lock()
	defer lk.Unlock()

	s.mu.Lock()
	sb, ok := s.sandboxes[userID]
	if !ok || (sb.State != model.StateRunning && sb.State != model.StatePaused) {
		s.mu.Unlock()
		return nil
	}
	if sb.ActiveExecCount > 0 {
		s.mu.Unlock()
		return fmt.Errorf("sandbox %s has active tool execution", userID)
	}
	sb.State = model.StateSuspending
	cp := *sb
	s.mu.Unlock()

	s.publish(userID, "state_change", "", "suspending to snapshot: "+reason, nil)

	// Capture final visual frame before pausing so UI can display last state while sleeping.
	if pngBytes, err := s.driver.GetScreenshot(ctx, &cp); err == nil && len(pngBytes) > 0 {
		b64 := base64.StdEncoding.EncodeToString(pngBytes)
		s.mu.Lock()
		s.thumbnails[userID] = b64
		s.mu.Unlock()
		s.publish(userID, "screenshot", "", "saved pre-suspend frame", map[string]string{
			"image_b64": b64,
		})
	}

	if err := s.driver.Suspend(ctx, &cp, defaultSnapshotTag); err != nil {
		s.mu.Lock()
		sb.State = model.StateRunning
		sb.LastError = err.Error()
		s.mu.Unlock()
		return err
	}

	now := time.Now()
	s.mu.Lock()
	if cp.Slot >= 0 && cp.Slot < len(s.slots) && s.slots[cp.Slot] == userID {
		s.slots[cp.Slot] = ""
	}
	sb.State = model.StateSuspended
	sb.Slot = -1
	sb.PID = 0
	sb.AgentURL = ""
	sb.VNCPort = 0
	sb.QMPSock = ""
	sb.HasSnapshot = true
	sb.SnapshotTag = defaultSnapshotTag
	sb.LastSnapshotAt = &now
	s.saveStateLocked()
	out := *sb
	s.mu.Unlock()

	s.publish(userID, "state_change", "", "suspended and slot freed ("+reason+")", out)
	return nil
}

// Stop shuts down a running sandbox without taking a snapshot.
func (s *Scheduler) Stop(ctx context.Context, userID string) error {
	lk := s.userLock(userID)
	lk.Lock()
	defer lk.Unlock()

	s.mu.Lock()
	sb, ok := s.sandboxes[userID]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	cp := *sb
	s.mu.Unlock()

	if cp.State == model.StateRunning || cp.State == model.StatePaused {
		if err := s.driver.Stop(ctx, &cp); err != nil {
			return err
		}
	}

	s.mu.Lock()
	if cp.Slot >= 0 && cp.Slot < len(s.slots) && s.slots[cp.Slot] == userID {
		s.slots[cp.Slot] = ""
	}
	sb.State = model.StateStopped
	sb.Slot = -1
	sb.PID = 0
	sb.AgentURL = ""
	sb.VNCPort = 0
	sb.QMPSock = ""
	s.saveStateLocked()
	out := *sb
	s.mu.Unlock()

	s.publish(userID, "state_change", "", "stopped", out)
	return nil
}

// SetTakeover marks whether a human user is actively controlling the sandbox UI.
func (s *Scheduler) SetTakeover(userID string, active bool) {
	s.mu.Lock()
	if sb, ok := s.sandboxes[userID]; ok {
		sb.TakeoverActive = active
		sb.LastActivityAt = time.Now()
	}
	s.mu.Unlock()
	s.publish(userID, "state_change", "", fmt.Sprintf("human takeover=%v", active), nil)
}

// AddWatcher adjusts the active web viewer count for eviction priority.
func (s *Scheduler) AddWatcher(userID string, delta int) {
	s.mu.Lock()
	if sb, ok := s.sandboxes[userID]; ok {
		sb.WatchingCount += delta
		if sb.WatchingCount < 0 {
			sb.WatchingCount = 0
		}
	}
	s.mu.Unlock()
}

// LastThumbnail returns the cached base64 PNG thumbnail (if any) for a suspended sandbox.
func (s *Scheduler) LastThumbnail(userID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.thumbnails[userID]
}

// GetSandbox returns a copy of the sandbox metadata.
func (s *Scheduler) GetSandbox(userID string) (*model.Sandbox, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb, ok := s.sandboxes[userID]
	if !ok {
		return nil, false
	}
	cp := *sb
	return &cp, true
}

func (s *Scheduler) acquireSlot(ctx context.Context, requester string) (int, error) {
	s.mu.Lock()
	s.queueDepth++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.queueDepth--
		s.mu.Unlock()
	}()

	notifiedQueue := false
	for {
		s.mu.Lock()
		group, max, used := s.tenantUsageLocked(requester)
		if max > 0 && used >= max {
			victim := s.pickEvictionVictimLocked(requester, group)
			s.mu.Unlock()
			if victim != "" {
				if err := s.Suspend(ctx, victim, "tenant quota for "+requester); err == nil {
					continue
				}
			}
		} else {
			for i, occupant := range s.slots {
				if occupant == "" {
					s.slots[i] = requester
					s.mu.Unlock()
					return i, nil
				}
			}
			victim := s.pickEvictionVictimLocked(requester, "")
			s.mu.Unlock()
			if victim != "" {
				if err := s.Suspend(ctx, victim, "slot preempted for "+requester); err == nil {
					continue
				}
			}
		}

		if !notifiedQueue {
			notifiedQueue = true
			s.publish(requester, "queue_wait", "", "all slots busy, waiting for next available slot", nil)
		}

		select {
		case <-ctx.Done():
			return -1, fmt.Errorf("timed out waiting for slot: %w", ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Scheduler) tenantUsageLocked(requester string) (group string, max int, used int) {
	if s.quota == nil {
		return "", 0, 0
	}
	group, max = s.quota(requester)
	if group == "" || max <= 0 {
		return group, 0, 0
	}
	for _, uid := range s.slots {
		if uid == "" || uid == requester {
			continue
		}
		g, _ := s.quota(uid)
		if g == group {
			used++
		}
	}
	return group, max, used
}

func (s *Scheduler) pickEvictionVictimLocked(requester, restrictTenant string) string {
	var best *model.Sandbox
	for _, uid := range s.slots {
		if uid == "" || uid == requester {
			continue
		}
		sb := s.sandboxes[uid]
		if sb == nil || (sb.State != model.StateRunning && sb.State != model.StatePaused) {
			continue
		}
		if sb.ActiveExecCount > 0 || sb.TakeoverActive {
			continue
		}
		if restrictTenant != "" && s.quota != nil {
			g, _ := s.quota(uid)
			if g != restrictTenant {
				continue
			}
		}
		if best == nil || victimScore(sb) < victimScore(best) {
			best = sb
		}
	}
	if best == nil {
		return ""
	}
	return best.UserID
}

// Lower score = preferred eviction candidate (unwatched & oldest activity first).
func victimScore(sb *model.Sandbox) int64 {
	score := sb.LastActivityAt.UnixMilli()
	if sb.WatchingCount > 0 {
		score += 30_000 // Prefer keeping sandboxes someone is actively watching.
	}
	if sb.State == model.StatePaused {
		score -= 1_000_000_000_000 // Memory-paused guests are idle; evict them before a running one.
	}
	return score
}

func (s *Scheduler) qemuDeadLocked(sb *model.Sandbox) bool {
	if s.driver.Name() != "qemu" || sb.PID <= 0 {
		return false
	}
	if syscall.Kill(sb.PID, 0) != nil {
		return true
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", sb.PID))
	if err != nil {
		return false
	}
	if idx := strings.LastIndexByte(string(raw), ')'); idx >= 0 && idx+2 < len(raw) {
		state := raw[idx+2]
		if state == 'Z' || state == 'X' {
			return true
		}
	}
	return false
}

func (s *Scheduler) releaseSlotLocked(slot int, owner string) {
	if slot >= 0 && slot < len(s.slots) && s.slots[slot] == owner {
		s.slots[slot] = ""
	}
}

func (s *Scheduler) releaseSlot(slot int, owner string) {
	s.mu.Lock()
	s.releaseSlotLocked(slot, owner)
	s.mu.Unlock()
}

// Shutdown cleanly snapshots all running sandboxes before control-plane exit so user sessions survive restarts.
func (s *Scheduler) Shutdown(ctx context.Context) {
	s.mu.Lock()
	var running []string
	for _, uid := range s.slots {
		if uid != "" {
			if sb := s.sandboxes[uid]; sb != nil && (sb.State == model.StateRunning || sb.State == model.StatePaused) {
				running = append(running, uid)
			}
		}
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	for _, uid := range running {
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			if err := s.Suspend(ctx, u, "server shutdown"); err != nil {
				_ = s.Stop(ctx, u)
			}
		}(uid)
	}
	wg.Wait()
}

func (s *Scheduler) publish(userID, typ, tool, msg string, data any) {
	if s.bus == nil {
		return
	}
	s.bus.Publish(model.Event{
		Timestamp: time.Now(),
		UserID:    userID,
		Type:      typ,
		Tool:      tool,
		Message:   msg,
		Data:      data,
	})
}

// Ready verifies that persistent state storage is writable and required driver assets exist.
func (s *Scheduler) Ready() error {
	f, err := os.CreateTemp(s.cfg.DataDir, ".readyz-*")
	if err != nil {
		return fmt.Errorf("data dir not writable: %w", err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)

	if s.cfg.Driver == "qemu" && s.cfg.BaseImage != "" {
		if _, err := os.Stat(s.cfg.BaseImage); err != nil {
			return fmt.Errorf("base image unavailable: %w", err)
		}
	}
	return nil
}

func (s *Scheduler) statePath() string {
	return filepath.Join(s.cfg.DataDir, "state.json")
}

func (s *Scheduler) loadState() {
	raw, err := os.ReadFile(s.statePath())
	if err != nil {
		return
	}
	var saved []*model.Sandbox
	if err := json.Unmarshal(raw, &saved); err != nil {
		return
	}
	for _, sb := range saved {
		// On control plane restart, previously running VMs are no longer tracked in memory;
		// restore to suspended if snapshot exists, otherwise stopped.
		if sb.State == model.StateRunning || sb.State == model.StatePaused || sb.State == model.StateWaking || sb.State == model.StateSuspending {
			if sb.HasSnapshot && sb.SnapshotTag != "" {
				sb.State = model.StateSuspended
			} else {
				sb.State = model.StateStopped
			}
		}
		sb.Slot = -1
		sb.PID = 0
		sb.AgentURL = ""
		sb.VNCPort = 0
		sb.QMPSock = ""
		sb.ActiveExecCount = 0
		sb.WatchingCount = 0
		sb.TakeoverActive = false
		s.sandboxes[sb.UserID] = sb
	}
}

func (s *Scheduler) saveStateLocked() {
	list := make([]*model.Sandbox, 0, len(s.sandboxes))
	for _, sb := range s.sandboxes {
		list = append(list, sb)
	}
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err == nil {
		_ = os.Rename(tmp, s.statePath())
	}
}
