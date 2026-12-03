package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pbkdf2Iterations = 120_000
	sessionTTL       = 7 * 24 * time.Hour
	codeTTL          = 10 * time.Minute
	codeCooldown     = 60 * time.Second
	maxCodeAttempts  = 5
)

var (
	// ErrUserExists is returned when registering an already claimed email.
	ErrUserExists = errors.New("email already registered")
	// ErrInvalidCredentials is returned on failed login attempts.
	ErrInvalidCredentials = errors.New("invalid email or password")
	// ErrInvalidInput is returned when email, code, or password fails validation.
	ErrInvalidInput = errors.New("invalid email, code, or password format")
	// ErrInvalidCode is returned when a verification code is missing, wrong, or expired.
	ErrInvalidCode = errors.New("invalid or expired verification code")
	// ErrCodeCooldown is returned when requesting verification codes too frequently.
	ErrCodeCooldown = errors.New("please wait before requesting another code")
	// ErrForbidden is returned when the caller cannot manage the tenant.
	ErrForbidden = errors.New("forbidden")
	// ErrNotFound is returned when the tenant or user does not exist.
	ErrNotFound = errors.New("not found")
	// ErrUserInOtherTenant is returned when the invitee already belongs to a shared tenant.
	ErrUserInOtherTenant = errors.New("user already belongs to another tenant")

	codePattern = regexp.MustCompile(`^\d{6}$`)
)

// User represents a registered Zeno account owning an isolated cloud computer.
type User struct {
	ID             string    `json:"id"`
	Username       string    `json:"username"`
	Email          string    `json:"email"`
	DisplayName    string    `json:"display_name"`
	Role           string    `json:"role,omitempty"` // "admin" or "user" (platform role)
	TenantID       string    `json:"tenant_id,omitempty"`
	TenantName     string    `json:"tenant_name,omitempty"`
	TenantRole     string    `json:"tenant_role,omitempty"` // owner, admin, member
	TenantMaxSlots int       `json:"tenant_max_slots,omitempty"`
	PasswordHash   string    `json:"password_hash,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	LastLoginAt    time.Time `json:"last_login_at,omitempty"`
}

// PublicUser returns a copy safe for JSON serialization without PasswordHash.
func (u User) PublicUser() User {
	u.PasswordHash = ""
	return u
}

type sessionRecord struct {
	TokenHash string    `json:"token_hash"`
	UserID    string    `json:"user_id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type verificationRecord struct {
	Email      string    `json:"email"`
	CodeHash   string    `json:"code_hash"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	LastSentAt time.Time `json:"last_sent_at"`
	Attempts   int       `json:"attempts"`
}

type persistedData struct {
	Users      map[string]User               `json:"users"`
	Sessions   map[string]sessionRecord      `json:"sessions"`
	EmailCodes map[string]verificationRecord `json:"email_codes,omitempty"`
	Tenants    map[string]Tenant             `json:"tenants,omitempty"`
}

// Store persists user accounts, email verification codes, and session tokens under DataDir/auth.json.
type Store struct {
	path string

	mu           sync.RWMutex
	users        map[string]User   // keyed by opaque user ID
	byEmail      map[string]string // lowercase email -> user ID
	sessions     map[string]sessionRecord
	emailCodes   map[string]verificationRecord
	adminEmails  map[string]struct{}
	tenants      map[string]Tenant
	defaultSlots int
}

// NewStore opens or initializes the authentication store at dataDir/auth.json.
func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	st := &Store{
		path:        filepath.Join(dataDir, "auth.json"),
		users:       make(map[string]User),
		byEmail:     make(map[string]string),
		sessions:    make(map[string]sessionRecord),
		emailCodes:  make(map[string]verificationRecord),
		adminEmails: make(map[string]struct{}),
		tenants:     make(map[string]Tenant),
	}
	if err := st.load(); err != nil {
		return nil, err
	}
	return st, nil
}

// SetAdminEmails configures explicit admin emails (in addition to the first registered user).
func (s *Store) SetAdminEmails(emails []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adminEmails = make(map[string]struct{}, len(emails))
	for _, raw := range emails {
		if e := strings.ToLower(strings.TrimSpace(raw)); e != "" {
			s.adminEmails[e] = struct{}{}
			if uid, ok := s.byEmail[e]; ok {
				u := s.users[uid]
				u.Role = "admin"
				s.users[uid] = u
			}
		}
	}
	if len(s.users) > 0 {
		_ = s.saveLocked()
	}
}

// SetDefaultTenantSlots sets the slot cap applied to newly created personal tenants and backfills users that have none.
func (s *Store) SetDefaultTenantSlots(n int) {
	if n < 0 {
		n = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaultSlots = n
	for id := range s.users {
		s.attachPersonalTenantLocked(id)
	}
	if len(s.users) > 0 {
		_ = s.saveLocked()
	}
}

// UserCount returns the number of registered accounts.
func (s *Store) UserCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.users)
}

func normalizeEmail(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 254 {
		return "", fmt.Errorf("%w: valid email is required", ErrInvalidInput)
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed {
		return "", fmt.Errorf("%w: invalid email format", ErrInvalidInput)
	}
	parts := strings.Split(addr.Address, "@")
	if len(parts) != 2 || parts[0] == "" || !strings.Contains(parts[1], ".") {
		return "", fmt.Errorf("%w: invalid email domain", ErrInvalidInput)
	}
	return strings.ToLower(addr.Address), nil
}

// RequestEmailCode generates a 6-digit verification code for registration and enforces resend cooldown.
func (s *Store) RequestEmailCode(rawEmail string) (string, error) {
	email, err := normalizeEmail(rawEmail)
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.byEmail[email]; exists {
		return "", ErrUserExists
	}

	now := time.Now().UTC()
	if prev, ok := s.emailCodes[email]; ok {
		elapsed := now.Sub(prev.LastSentAt)
		if elapsed < codeCooldown && now.Before(prev.ExpiresAt) {
			rem := int((codeCooldown - elapsed).Seconds()) + 1
			return "", fmt.Errorf("%w (%ds)", ErrCodeCooldown, rem)
		}
	}

	code, err := generateNumericCode(6)
	if err != nil {
		return "", err
	}

	// Clean expired verification codes lazily.
	for k, v := range s.emailCodes {
		if now.After(v.ExpiresAt) {
			delete(s.emailCodes, k)
		}
	}

	s.emailCodes[email] = verificationRecord{
		Email:      email,
		CodeHash:   hashCode(email, code),
		CreatedAt:  now,
		ExpiresAt:  now.Add(codeTTL),
		LastSentAt: now,
		Attempts:   0,
	}
	if err := s.saveLocked(); err != nil {
		return "", err
	}
	return code, nil
}

// RegisterDirect creates a new user account with email + password when email OTP is disabled.
func (s *Store) RegisterDirect(rawEmail, displayName, password string) (User, string, time.Time, error) {
	return s.registerAccount(rawEmail, "", displayName, password, false)
}

// RegisterWithEmail verifies the 6-digit email code, creates a new user account, and issues a session token.
func (s *Store) RegisterWithEmail(rawEmail, rawCode, displayName, password string) (User, string, time.Time, error) {
	return s.registerAccount(rawEmail, rawCode, displayName, password, true)
}

func (s *Store) registerAccount(rawEmail, rawCode, displayName, password string, requireCode bool) (User, string, time.Time, error) {
	email, err := normalizeEmail(rawEmail)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	code := strings.TrimSpace(rawCode)
	if requireCode && !codePattern.MatchString(code) {
		return User{}, "", time.Time{}, fmt.Errorf("%w: 6-digit verification code required", ErrInvalidCode)
	}
	if len(password) < 6 || len(password) > 256 {
		return User{}, "", time.Time{}, fmt.Errorf("%w: password must be 6-256 characters", ErrInvalidInput)
	}

	dname := strings.TrimSpace(displayName)
	if dname == "" {
		dname = strings.SplitN(email, "@", 2)[0]
	}

	hash, err := hashPassword(password)
	if err != nil {
		return User{}, "", time.Time{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, exists := s.byEmail[email]; exists {
		return User{}, "", time.Time{}, ErrUserExists
	}

	now := time.Now().UTC()
	if requireCode {
		rec, ok := s.emailCodes[email]
		if !ok || now.After(rec.ExpiresAt) {
			delete(s.emailCodes, email)
			_ = s.saveLocked()
			return User{}, "", time.Time{}, ErrInvalidCode
		}
		expectedHash := hashCode(email, code)
		if subtle.ConstantTimeCompare([]byte(rec.CodeHash), []byte(expectedHash)) != 1 {
			rec.Attempts++
			if rec.Attempts >= maxCodeAttempts {
				delete(s.emailCodes, email)
			} else {
				s.emailCodes[email] = rec
			}
			_ = s.saveLocked()
			return User{}, "", time.Time{}, ErrInvalidCode
		}
	}

	uid, err := generateUserID()
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	for {
		if _, collision := s.users[uid]; !collision {
			break
		}
		uid, err = generateUserID()
		if err != nil {
			return User{}, "", time.Time{}, err
		}
	}

	role := "user"
	if len(s.users) == 0 {
		role = "admin"
	} else if _, isAdmin := s.adminEmails[email]; isAdmin {
		role = "admin"
	}

	u := User{
		ID:           uid,
		Username:     uid,
		Email:        email,
		DisplayName:  dname,
		Role:         role,
		PasswordHash: hash,
		CreatedAt:    now,
		LastLoginAt:  now,
	}
	s.users[uid] = u
	s.byEmail[email] = uid
	s.attachPersonalTenantLocked(uid)
	u = s.users[uid]
	delete(s.emailCodes, email)

	tok, exp, err := s.createSessionLocked(uid, now)
	if err != nil {
		delete(s.tenants, u.TenantID)
		delete(s.users, uid)
		delete(s.byEmail, email)
		return User{}, "", time.Time{}, err
	}
	if err := s.saveLocked(); err != nil {
		return User{}, "", time.Time{}, err
	}
	return s.publicize(u), tok, exp, nil
}

// Login validates email and password and returns a fresh session token.
func (s *Store) Login(emailOrID, password string) (User, string, time.Time, error) {
	key := strings.ToLower(strings.TrimSpace(emailOrID))
	if key == "" || password == "" {
		return User{}, "", time.Time{}, ErrInvalidCredentials
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	uid, ok := s.byEmail[key]
	if !ok {
		uid = key
	}
	u, exists := s.users[uid]
	if !exists || !verifyPassword(password, u.PasswordHash) {
		return User{}, "", time.Time{}, ErrInvalidCredentials
	}

	now := time.Now().UTC()
	u.LastLoginAt = now
	s.users[uid] = u

	tok, exp, err := s.createSessionLocked(uid, now)
	if err != nil {
		return User{}, "", time.Time{}, err
	}
	if err := s.saveLocked(); err != nil {
		return User{}, "", time.Time{}, err
	}
	return s.publicize(u), tok, exp, nil
}

// Authenticate validates a bearer/cookie session token and returns the owning user.
func (s *Store) Authenticate(token string) (User, bool) {
	if token == "" {
		return User{}, false
	}
	th := hashToken(token)

	s.mu.RLock()
	rec, ok := s.sessions[th]
	if !ok || time.Now().UTC().After(rec.ExpiresAt) {
		s.mu.RUnlock()
		return User{}, false
	}
	u, exists := s.users[rec.UserID]
	if !exists {
		s.mu.RUnlock()
		return User{}, false
	}
	out := s.publicize(u)
	s.mu.RUnlock()
	return out, true
}

// Logout invalidates the given session token.
func (s *Store) Logout(token string) error {
	if token == "" {
		return nil
	}
	th := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessions[th]; ok {
		delete(s.sessions, th)
		return s.saveLocked()
	}
	return nil
}

func (s *Store) createSessionLocked(userID string, now time.Time) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	th := hashToken(tok)
	exp := now.Add(sessionTTL)

	for k, v := range s.sessions {
		if now.After(v.ExpiresAt) {
			delete(s.sessions, k)
		}
	}
	s.sessions[th] = sessionRecord{
		TokenHash: th,
		UserID:    userID,
		CreatedAt: now,
		ExpiresAt: exp,
	}
	return tok, exp, nil
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var data persistedData
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	now := time.Now().UTC()
	if data.Users != nil {
		hasAdmin := false
		earliestID := ""
		var earliestAt time.Time
		for k, u := range data.Users {
			if u.ID == "" {
				u.ID = k
			}
			if u.Username == "" {
				u.Username = u.ID
			}
			if u.Role == "admin" {
				hasAdmin = true
			}
			if earliestID == "" || u.CreatedAt.Before(earliestAt) || (u.CreatedAt.Equal(earliestAt) && u.ID < earliestID) {
				earliestID = u.ID
				earliestAt = u.CreatedAt
			}
			s.users[u.ID] = u
			if u.Email != "" {
				s.byEmail[strings.ToLower(u.Email)] = u.ID
			}
		}
		if len(s.users) > 0 {
			changed := false
			if !hasAdmin && earliestID != "" {
				u := s.users[earliestID]
				u.Role = "admin"
				s.users[earliestID] = u
				changed = true
			}
			for id, u := range s.users {
				if u.Role == "" {
					u.Role = "user"
					s.users[id] = u
					changed = true
				}
			}
			if changed {
				_ = s.saveLocked()
			}
		}
	}
	if data.Sessions != nil {
		for k, v := range data.Sessions {
			if now.Before(v.ExpiresAt) {
				s.sessions[k] = v
			}
		}
	}
	if data.EmailCodes != nil {
		for k, v := range data.EmailCodes {
			if now.Before(v.ExpiresAt) {
				s.emailCodes[k] = v
			}
		}
	}
	if data.Tenants != nil {
		s.tenants = data.Tenants
	}
	return nil
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(persistedData{
		Users:      s.users,
		Sessions:   s.sessions,
		EmailCodes: s.emailCodes,
		Tenants:    s.tenants,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func generateUserID() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "u_" + hex.EncodeToString(b), nil
}

func generateNumericCode(digits int) (string, error) {
	max := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", digits, n.Int64()), nil
}

func hashCode(email, code string) string {
	sum := sha256.Sum256([]byte(email + ":" + code))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, 32)
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s",
		pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters < 10_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) == 0 {
		return false
	}
	actual := pbkdf2SHA256([]byte(password), salt, iters, len(expected))
	return subtle.ConstantTimeCompare(actual, expected) == 1
}

// pbkdf2SHA256 implements RFC 2898 PBKDF2 using HMAC-SHA256 with Go stdlib only.
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	const hLen = 32
	numBlocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, numBlocks*hLen)
	u := make([]byte, hLen)
	t := make([]byte, hLen)

	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		sum := mac.Sum(u[:0])
		copy(t, sum)

		for i := 2; i <= iter; i++ {
			mac.Reset()
			mac.Write(sum)
			sum = mac.Sum(u[:0])
			for j := range t {
				t[j] ^= sum[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
