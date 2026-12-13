package sandbox

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/store"
)

type fakeRuntime struct {
	mu            sync.Mutex
	states        map[string]ContainerStatus
	unpauses      int
	starts        int
	existingStart int
	stops         int
	removes       int
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{states: make(map[string]ContainerStatus)}
}

func (f *fakeRuntime) Inspect(_ context.Context, name string) (ContainerStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, ok := f.states[name]; ok {
		return st, nil
	}
	return ContainerStatus{Exists: false, State: model.StateStopped}, nil
}

func (f *fakeRuntime) CreateAndStart(_ context.Context, name, _, _ string) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.states[name] = ContainerStatus{Exists: true, State: model.StateRunning, AgentPort: 18100, VNCPort: 5910}
	return 18100, 5910, nil
}

func (f *fakeRuntime) StartExisting(_ context.Context, name string) (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.existingStart++
	st := f.states[name]
	st.State = model.StateRunning
	st.AgentPort = 18100
	st.VNCPort = 5910
	f.states[name] = st
	return 18100, 5910, nil
}

func (f *fakeRuntime) Pause(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.states[name]
	st.State = model.StatePaused
	f.states[name] = st
	return nil
}

func (f *fakeRuntime) Unpause(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unpauses++
	st := f.states[name]
	st.State = model.StateRunning
	f.states[name] = st
	return nil
}

func (f *fakeRuntime) Stop(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	st := f.states[name]
	st.State = model.StateStopped
	st.AgentPort = 0
	st.VNCPort = 0
	f.states[name] = st
	return nil
}

func (f *fakeRuntime) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removes++
	delete(f.states, name)
	return nil
}

func (f *fakeRuntime) WaitReady(context.Context, string) error { return nil }
func (f *fakeRuntime) SyncTime(context.Context, string) error  { return nil }
func (f *fakeRuntime) Exec(context.Context, string, model.ExecRequest) (*model.ExecResult, error) {
	return &model.ExecResult{Stdout: "ok"}, nil
}
func (f *fakeRuntime) ReadFile(context.Context, string, model.FileReadRequest) (*model.FileReadResult, error) {
	return &model.FileReadResult{}, nil
}
func (f *fakeRuntime) WriteFile(context.Context, string, model.FileWriteRequest) error { return nil }
func (f *fakeRuntime) ListFiles(context.Context, string, string) ([]model.FileEntry, error) {
	return nil, nil
}
func (f *fakeRuntime) BrowserAction(context.Context, string, model.BrowserActionRequest) (*model.BrowserActionResult, error) {
	return &model.BrowserActionResult{OK: true}, nil
}
func (f *fakeRuntime) DesktopAction(context.Context, string, model.DesktopActionRequest) (*model.DesktopActionResult, error) {
	return &model.DesktopActionResult{OK: true}, nil
}
func (f *fakeRuntime) Screenshot(context.Context, string) ([]byte, error) { return []byte("png"), nil }

func TestSandboxTwoTierPersistenceWatchLockAndLRUEviction(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	u1 := model.User{ID: "u1", Email: "alice@example.com", Username: "alice", Role: "admin", CreatedAt: time.Now()}
	u2 := model.User{ID: "u2", Email: "bob@example.com", Username: "bob", Role: "user", CreatedAt: time.Now()}
	_ = st.CreateUser(u1, "hash")
	_ = st.CreateUser(u2, "hash")

	cfg := config.Default()
	cfg.DataDir = dir
	cfg.MaxWarmSandboxes = 1
	cfg.IdleFreeze = 10 * time.Millisecond
	cfg.IdleStop = 30 * time.Millisecond
	rt := newFakeRuntime()
	mgr := NewManager(cfg, st, rt, events.NewBus())
	ctx := context.Background()

	// 1. Cold start -> Pause -> Memory resume (ms)
	sb, err := mgr.Wake(ctx, u1)
	if err != nil || sb.LastResumeTier != "cold" {
		t.Fatalf("expected cold wake, got %+v err=%v", sb, err)
	}
	if _, err := mgr.Freeze(ctx, u1); err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	sb, err = mgr.Wake(ctx, u1)
	if err != nil || sb.LastResumeTier != "memory" || rt.unpauses != 1 {
		t.Fatalf("expected memory resume, got %+v", sb)
	}

	// 2. VNC watcher pins against idle freeze
	mgr.BeginWatch(u1.ID)
	time.Sleep(20 * time.Millisecond)
	mgr.reapIdle(ctx)
	cur, _ := mgr.Status(ctx, u1)
	if cur.State != model.StateRunning {
		t.Fatalf("expected running while VNC watched, got %s", cur.State)
	}
	mgr.EndWatch(u1.ID)

	// 3. Two-tier idle reaper: Running -> Paused -> Stopped (disk preserved!)
	time.Sleep(15 * time.Millisecond)
	mgr.reapIdle(ctx)
	cur, _ = mgr.Status(ctx, u1)
	if cur.State != model.StatePaused {
		t.Fatalf("expected paused after IdleFreeze, got %s", cur.State)
	}
	time.Sleep(25 * time.Millisecond)
	mgr.reapIdle(ctx)
	cur, _ = mgr.Status(ctx, u1)
	if cur.State != model.StateStopped || rt.stops != 1 || rt.removes != 0 {
		t.Fatalf("expected stopped (not removed) after IdleStop, got state=%s stops=%d removes=%d", cur.State, rt.stops, rt.removes)
	}

	// 4. Wake stopped container reuses existing disk ("disk" tier via docker start, not fresh create!)
	sb, err = mgr.Wake(ctx, u1)
	if err != nil || sb.LastResumeTier != "disk" || rt.existingStart != 1 || rt.starts != 1 {
		t.Fatalf("expected disk resume via StartExisting, got %+v existingStart=%d starts=%d", sb, rt.existingStart, rt.starts)
	}

	// 5. LRU warm pool eviction: freeze u1, wake u2 -> u1 evicted to stopped
	_, _ = mgr.Freeze(ctx, u1)
	if _, err := mgr.Wake(ctx, u2); err != nil {
		t.Fatalf("Wake u2: %v", err)
	}
	u1Cur, _ := mgr.Status(ctx, u1)
	if u1Cur.State != model.StateStopped {
		t.Fatalf("expected u1 evicted to stopped under MaxWarmSandboxes=1, got %s", u1Cur.State)
	}

	// 6. Explicit Reset removes container so next wake is cold
	if _, err := mgr.Reset(ctx, u1); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if rt.removes != 1 {
		t.Fatalf("expected 1 remove on Reset, got %d", rt.removes)
	}
}
