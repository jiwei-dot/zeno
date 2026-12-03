package auth_test

import (
	"errors"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/auth"
)

func TestTenantsIsolateMembers(t *testing.T) {
	dir := t.TempDir()
	st, err := auth.NewStore(dir)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	st.SetDefaultTenantSlots(1)

	owner, _, _, err := st.RegisterDirect("owner@example.com", "Owner", "secret123")
	if err != nil {
		t.Fatalf("register owner: %v", err)
	}
	guest, _, _, err := st.RegisterDirect("guest@example.com", "Guest", "secret123")
	if err != nil {
		t.Fatalf("register guest: %v", err)
	}
	if owner.TenantID == "" || owner.TenantID == guest.TenantID || owner.TenantRole != "owner" || owner.TenantMaxSlots != 1 {
		t.Fatalf("expected separate personal tenants, owner=%+v guest=%+v", owner, guest)
	}

	if _, err := st.AddMember(guest, "nobody@example.com"); !errors.Is(err, auth.ErrNotFound) {
		t.Fatalf("expected not found, got %v", err)
	}
	view, err := st.AddMember(owner, "guest@example.com")
	if err != nil {
		t.Fatalf("add member: %v", err)
	}
	if len(view.Members) != 2 {
		t.Fatalf("expected 2 members, got %+v", view.Members)
	}

	moved, _, _, err := st.Login("guest@example.com", "secret123")
	if err != nil {
		t.Fatalf("login guest: %v", err)
	}
	if moved.TenantID != owner.TenantID || moved.TenantRole != "member" {
		t.Fatalf("guest should join owner tenant as member, got %+v", moved)
	}
	ids := st.VisibleSandboxIDs(moved)
	if len(ids) != 1 || ids[0] != moved.ID {
		t.Fatalf("member should only see their own sandbox, got %v", ids)
	}
	ownerIDs := st.VisibleSandboxIDs(owner)
	if len(ownerIDs) != 2 {
		t.Fatalf("owner should see both sandboxes, got %v", ownerIDs)
	}
	if tid, slots := st.QuotaFor(moved.ID); tid != owner.TenantID || slots != 1 {
		t.Fatalf("quota = %s/%d", tid, slots)
	}

	outsider, _, _, err := st.RegisterDirect("outsider@example.com", "Outsider", "secret123")
	if err != nil {
		t.Fatalf("register outsider: %v", err)
	}
	if outsider.TenantID == "" || outsider.TenantID == owner.TenantID || outsider.TenantRole != "owner" {
		t.Fatalf("outsider should keep a personal tenant, got %+v", outsider)
	}
	if _, err := st.AddMember(outsider, "guest@example.com"); !errors.Is(err, auth.ErrUserInOtherTenant) {
		t.Fatalf("expected user already in another tenant, got %v", err)
	}
	if _, err := st.AddMember(moved, "outsider@example.com"); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("member must not invite, got %v", err)
	}

	st2, err := auth.NewStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	again, _, _, err := st2.Login("guest@example.com", "secret123")
	if err != nil {
		t.Fatalf("relogin: %v", err)
	}
	if again.TenantID != owner.TenantID || again.TenantRole != "member" {
		t.Fatalf("tenant membership did not persist: %+v", again)
	}
}
