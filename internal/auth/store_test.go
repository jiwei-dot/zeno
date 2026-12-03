package auth_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/jiwei/agent-sandbox/internal/auth"
)

func TestEmailVerificationRegisterLoginLogoutPersistence(t *testing.T) {
	dir := t.TempDir()
	st, err := auth.NewStore(dir)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	if st.UserCount() != 0 {
		t.Fatalf("expected 0 preset users, got %d", st.UserCount())
	}

	if _, err := st.RequestEmailCode("not-an-email"); !errors.Is(err, auth.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput on bad email, got %v", err)
	}

	code, err := st.RequestEmailCode("JiWei@Example.com")
	if err != nil {
		t.Fatalf("request code: %v", err)
	}
	if len(code) != 6 {
		t.Fatalf("expected 6-digit code, got %q", code)
	}

	// Resend immediately must trigger cooldown.
	if _, err := st.RequestEmailCode("jiwei@example.com"); !errors.Is(err, auth.ErrCodeCooldown) {
		t.Fatalf("expected ErrCodeCooldown, got %v", err)
	}

	// Wrong code rejected.
	if _, _, _, err := st.RegisterWithEmail("jiwei@example.com", "000000", "Jiwei", "secret123"); !errors.Is(err, auth.ErrInvalidCode) {
		t.Fatalf("expected ErrInvalidCode for wrong code, got %v", err)
	}

	// Correct code registers and assigns opaque sandbox ID.
	u, tok, _, err := st.RegisterWithEmail("JiWei@example.com", code, "Jiwei", "secret123")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if !strings.HasPrefix(u.ID, "u_") || u.Email != "jiwei@example.com" || u.DisplayName != "Jiwei" || u.PasswordHash != "" {
		t.Fatalf("unexpected registered user: %+v", u)
	}

	// Duplicate email cannot re-register or request code.
	if _, err := st.RequestEmailCode("jiwei@example.com"); !errors.Is(err, auth.ErrUserExists) {
		t.Fatalf("expected ErrUserExists on request code, got %v", err)
	}

	got, ok := st.Authenticate(tok)
	if !ok || got.ID != u.ID || got.Email != "jiwei@example.com" {
		t.Fatalf("expected token to authenticate, got ok=%v user=%+v", ok, got)
	}

	// Reopen store from disk to verify persistence of users and sessions.
	st2, err := auth.NewStore(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if st2.UserCount() != 1 {
		t.Fatalf("expected 1 persisted user, got %d", st2.UserCount())
	}
	if _, ok := st2.Authenticate(tok); !ok {
		t.Fatalf("expected session token persisted across restarts")
	}

	if _, _, _, err := st2.Login("jiwei@example.com", "wrong-pass"); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
	_, tok2, _, err := st2.Login("JIWEI@example.com", "secret123")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, ok := st2.Authenticate(tok2); !ok {
		t.Fatalf("expected login token to authenticate")
	}

	if err := st2.Logout(tok2); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if _, ok := st2.Authenticate(tok2); ok {
		t.Fatalf("expected logged out token to fail")
	}

	// RegisterDirect works without verification code when OTP is not enabled.
	u2, tok3, _, err := st2.RegisterDirect("Direct@Example.com", "", "pass1234")
	if err != nil {
		t.Fatalf("direct register: %v", err)
	}
	if u2.Email != "direct@example.com" || u2.DisplayName != "direct" {
		t.Fatalf("unexpected direct user: %+v", u2)
	}
	if _, ok := st2.Authenticate(tok3); !ok {
		t.Fatalf("expected direct registration token to authenticate")
	}
	if got.Role != "admin" {
		t.Fatalf("expected first user role=admin, got %q", got.Role)
	}
	if u2.Role != "user" {
		t.Fatalf("expected second user role=user, got %q", u2.Role)
	}

	st2.SetAdminEmails([]string{"direct@example.com"})
	promoted, ok := st2.Authenticate(tok3)
	if !ok || promoted.Role != "admin" {
		t.Fatalf("expected SetAdminEmails to promote user, got ok=%v role=%q", ok, promoted.Role)
	}
}
