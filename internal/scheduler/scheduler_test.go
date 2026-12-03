package scheduler_test

import (
	"context"
	"testing"
	"time"

	"github.com/jiwei/agent-sandbox/internal/config"
	"github.com/jiwei/agent-sandbox/internal/driver"
	"github.com/jiwei/agent-sandbox/internal/events"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/scheduler"
)

func testConfig(t *testing.T, maxSlots int) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Driver = "mock"
	cfg.MaxSlots = maxSlots
	cfg.IdleSuspend = 0
	return cfg
}

func TestFiveUsersShareTwoSlotsWithLRUAndSnapshots(t *testing.T) {
	cfg := testConfig(t, 2)
	bus := events.NewBus()
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, bus)
	if err != nil {
		t.Fatalf("new scheduler: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	users := []string{"alice", "bob", "charlie", "dave", "eve"}
	for _, u := range users {
		sb, err := sched.AcquireForExec(ctx, u)
		if err != nil {
			t.Fatalf("acquire %s: %v", u, err)
		}
		if _, err := drv.Exec(ctx, sb, model.ExecRequest{Cmd: "echo hello > owner.txt"}); err != nil {
			t.Fatalf("exec %s: %v", u, err)
		}
		sched.ReleaseExec(u)

		snap := sched.Snapshot()
		if snap.UsedSlots > 2 {
			t.Fatalf("used slots exceeded max (2): got %d", snap.UsedSlots)
		}
		time.Sleep(15 * time.Millisecond)
	}

	snap := sched.Snapshot()
	if snap.UsedSlots != 2 {
		t.Fatalf("expected 2 used slots, got %d", snap.UsedSlots)
	}

	// dave and eve should occupy the 2 active slots; alice/bob/charlie should be suspended with snapshots.
	byUser := map[string]*model.Sandbox{}
	for _, sb := range snap.Sandboxes {
		byUser[sb.UserID] = sb
	}
	for _, u := range []string{"alice", "bob", "charlie"} {
		sb := byUser[u]
		if sb.State != model.StateSuspended || !sb.HasSnapshot {
			t.Fatalf("expected %s suspended with snapshot, got state=%s hasSnapshot=%v", u, sb.State, sb.HasSnapshot)
		}
	}
	for _, u := range []string{"dave", "eve"} {
		if byUser[u].State != model.StateRunning {
			t.Fatalf("expected %s running, got %s", u, byUser[u].State)
		}
	}

	// Human takeover on dave must protect dave from eviction when alice wakes up.
	sched.SetTakeover("dave", true)
	if _, err := sched.Wake(ctx, "alice"); err != nil {
		t.Fatalf("wake alice: %v", err)
	}

	snap = sched.Snapshot()
	byUser = map[string]*model.Sandbox{}
	for _, sb := range snap.Sandboxes {
		byUser[sb.UserID] = sb
	}
	if byUser["dave"].State != model.StateRunning {
		t.Fatalf("expected dave protected by takeover, got %s", byUser["dave"].State)
	}
	if byUser["eve"].State != model.StateSuspended {
		t.Fatalf("expected eve evicted instead of dave, got %s", byUser["eve"].State)
	}
	if byUser["alice"].State != model.StateRunning {
		t.Fatalf("expected alice running after restore, got %s", byUser["alice"].State)
	}
}

func TestMemoryPauseResumesInMilliseconds(t *testing.T) {
	cfg := testConfig(t, 1)
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, events.NewBus())
	if err != nil {
		t.Fatalf("new scheduler: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := sched.Wake(ctx, "alice"); err != nil {
		t.Fatalf("cold wake: %v", err)
	}
	if err := sched.Pause(ctx, "alice", "test"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	paused, ok := sched.GetSandbox("alice")
	if !ok || paused.State != model.StatePaused || paused.Slot < 0 {
		t.Fatalf("expected alice paused while holding a slot, got %+v", paused)
	}

	started := time.Now()
	sb, err := sched.Wake(ctx, "alice")
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("memory wake: %v", err)
	}
	if sb.ResumeTier != "memory" {
		t.Fatalf("expected memory resume, got tier=%s state=%s", sb.ResumeTier, sb.State)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("memory resume took %s, want < 50ms", elapsed)
	}
	if sched.Snapshot().UsedSlots != 1 {
		t.Fatalf("pause/resume must keep the slot")
	}
}

func TestPausedSandboxIsSnapshottedWhenSlotIsNeeded(t *testing.T) {
	cfg := testConfig(t, 1)
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, events.NewBus())
	if err != nil {
		t.Fatalf("new scheduler: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := sched.Wake(ctx, "alice"); err != nil {
		t.Fatalf("wake alice: %v", err)
	}
	if err := sched.Pause(ctx, "alice", "test"); err != nil {
		t.Fatalf("pause alice: %v", err)
	}
	bob, err := sched.Wake(ctx, "bob")
	if err != nil {
		t.Fatalf("wake bob: %v", err)
	}
	if bob.State != model.StateRunning {
		t.Fatalf("expected bob running, got %s", bob.State)
	}
	alice, _ := sched.GetSandbox("alice")
	if alice.State != model.StateSuspended || !alice.HasSnapshot {
		t.Fatalf("expected paused alice snapshotted off the slot, got %+v", alice)
	}
}

func TestTenantQuotaDoesNotStealAnotherTenantsFreeSlot(t *testing.T) {
	cfg := testConfig(t, 2)
	drv := driver.NewMockDriver(cfg)
	sched, err := scheduler.New(cfg, drv, events.NewBus())
	if err != nil {
		t.Fatalf("new scheduler: %v", err)
	}
	sched.SetQuota(func(userID string) (string, int) {
		switch userID {
		case "alice", "bob":
			return "tenant-a", 1
		case "carol":
			return "tenant-b", 1
		default:
			return "", 0
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if _, err := sched.Wake(ctx, "alice"); err != nil {
		t.Fatalf("wake alice: %v", err)
	}
	if _, err := sched.Wake(ctx, "bob"); err != nil {
		t.Fatalf("wake bob: %v", err)
	}
	snap := sched.Snapshot()
	byUser := map[string]*model.Sandbox{}
	for _, sb := range snap.Sandboxes {
		byUser[sb.UserID] = sb
	}
	if byUser["alice"].State != model.StateSuspended || byUser["bob"].State != model.StateRunning {
		t.Fatalf("tenant cap should snapshot alice instead of using the free host slot: %+v", byUser)
	}
	if snap.UsedSlots != 1 {
		t.Fatalf("expected 1 used slot after tenant-a cap, got %d", snap.UsedSlots)
	}
	if _, err := sched.Wake(ctx, "carol"); err != nil {
		t.Fatalf("wake carol: %v", err)
	}
	carol, _ := sched.GetSandbox("carol")
	if carol.State != model.StateRunning || sched.Snapshot().UsedSlots != 2 {
		t.Fatalf("tenant-b should take the remaining host slot, carol=%s used=%d", carol.State, sched.Snapshot().UsedSlots)
	}
}
