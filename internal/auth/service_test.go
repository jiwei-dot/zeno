package auth

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/store"
)

func TestRegisterLoginAdminAndCapacity(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "zeno.db"), filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	svc := NewService(st, nil, nil, 2)

	u1, tok1, err := svc.Register("alice@example.com", "alice", "secret123", "")
	if err != nil {
		t.Fatalf("Register u1: %v", err)
	}
	if !u1.IsAdmin() {
		t.Fatalf("first user must be admin, got role=%q", u1.Role)
	}
	if got, ok := svc.Authenticate(tok1); !ok || got.ID != u1.ID {
		t.Fatalf("Authenticate u1 failed: ok=%v", ok)
	}

	u2, _, err := svc.Register("bob@example.com", "bob", "secret123", "")
	if err != nil {
		t.Fatalf("Register u2: %v", err)
	}
	if u2.IsAdmin() {
		t.Fatalf("second user should not be admin")
	}

	// Capacity limit = 2
	if _, _, err := svc.Register("carol@example.com", "carol", "secret123", ""); !errors.Is(err, ErrUserLimit) {
		t.Fatalf("expected ErrUserLimit, got %v", err)
	}

	// Login via username or email, logout invalidates token.
	loggedIn, tok2, err := svc.Login("bob", "secret123")
	if err != nil || loggedIn.ID != u2.ID {
		t.Fatalf("Login bob: %v", err)
	}
	svc.Logout(tok2)
	if _, ok := svc.Authenticate(tok2); ok {
		t.Fatal("expected logged out token to fail")
	}
}
