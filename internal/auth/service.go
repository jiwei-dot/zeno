package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jiwei/agent-sandbox/internal/model"
	"github.com/jiwei/agent-sandbox/internal/store"
	"golang.org/x/crypto/bcrypt"
)

var (
	usernameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,23}$`)

	ErrInvalidInput   = errors.New("invalid input")
	ErrUnauthorized   = errors.New("invalid email or password")
	ErrUserExists     = errors.New("account already exists")
	ErrUserLimit      = errors.New("user capacity reached")
	ErrCodeRequired   = errors.New("invalid or expired verification code")
)

const sessionTTL = 14 * 24 * time.Hour

// Service handles user registration, email verification, login, and session authentication.
type Service struct {
	store       *store.Store
	mailer      *Mailer
	adminEmails map[string]bool
	maxUsers    int
}

func NewService(st *store.Store, mailer *Mailer, adminEmails []string, maxUsers int) *Service {
	if mailer == nil {
		mailer = &Mailer{}
	}
	admins := make(map[string]bool, len(adminEmails))
	for _, e := range adminEmails {
		if norm := strings.ToLower(strings.TrimSpace(e)); norm != "" {
			admins[norm] = true
		}
	}
	return &Service{
		store:       st,
		mailer:      mailer,
		adminEmails: admins,
		maxUsers:    maxUsers,
	}
}

func (s *Service) EmailVerificationRequired() bool {
	return s.mailer != nil && s.mailer.Configured()
}

func (s *Service) SendRegistrationCode(email string) error {
	normEmail, err := normalizeEmail(email)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if !s.EmailVerificationRequired() {
		return ErrMailerNotConfigured
	}
	if _, _, err := s.store.GetUserByEmail(normEmail); err == nil {
		return ErrUserExists
	}
	code, err := randomDigits(6)
	if err != nil {
		return err
	}
	if err := s.store.SaveVerificationCode(normEmail, sha256Hex(code), time.Now().Add(10*time.Minute)); err != nil {
		return err
	}
	return s.mailer.SendVerificationCode(normEmail, code)
}

func (s *Service) Register(email, username, password, code string) (model.User, string, error) {
	normEmail, err := normalizeEmail(email)
	if err != nil {
		return model.User{}, "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	normUser := strings.ToLower(strings.TrimSpace(username))
	if !usernameRe.MatchString(normUser) {
		return model.User{}, "", fmt.Errorf("%w: username must be 2-24 chars starting with a-z (a-z, 0-9, _, -)", ErrInvalidInput)
	}
	if len(password) < 6 || len(password) > 128 {
		return model.User{}, "", fmt.Errorf("%w: password must be 6-128 characters", ErrInvalidInput)
	}

	if s.maxUsers > 0 {
		count, err := s.store.CountUsers()
		if err != nil {
			return model.User{}, "", err
		}
		if count >= s.maxUsers {
			return model.User{}, "", ErrUserLimit
		}
	}

	if _, _, err := s.store.GetUserByEmail(normEmail); err == nil {
		return model.User{}, "", ErrUserExists
	}
	if _, _, err := s.store.GetUserByUsername(normUser); err == nil {
		return model.User{}, "", ErrUserExists
	}

	if s.EmailVerificationRequired() {
		ok, err := s.store.VerifyAndConsumeCode(normEmail, sha256Hex(strings.TrimSpace(code)), time.Now())
		if err != nil {
			return model.User{}, "", err
		}
		if !ok {
			return model.User{}, "", ErrCodeRequired
		}
	}

	count, err := s.store.CountUsers()
	if err != nil {
		return model.User{}, "", err
	}
	role := "user"
	if count == 0 || s.adminEmails[normEmail] {
		role = "admin"
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return model.User{}, "", err
	}

	u := model.User{
		ID:        uuid.NewString(),
		Email:     normEmail,
		Username:  normUser,
		Role:      role,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.store.CreateUser(u, string(hash)); err != nil {
		return model.User{}, "", err
	}
	token, err := s.issueSession(u.ID)
	if err != nil {
		return model.User{}, "", err
	}
	return u, token, nil
}

func (s *Service) Login(identifier, password string) (model.User, string, error) {
	id := strings.ToLower(strings.TrimSpace(identifier))
	if id == "" || password == "" {
		return model.User{}, "", ErrUnauthorized
	}
	var (
		u    model.User
		hash string
		err  error
	)
	if strings.Contains(id, "@") {
		u, hash, err = s.store.GetUserByEmail(id)
	} else {
		u, hash, err = s.store.GetUserByUsername(id)
	}
	if err != nil {
		return model.User{}, "", ErrUnauthorized
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return model.User{}, "", ErrUnauthorized
	}
	token, err := s.issueSession(u.ID)
	if err != nil {
		return model.User{}, "", err
	}
	return u, token, nil
}

func (s *Service) Authenticate(token string) (model.User, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return model.User{}, false
	}
	u, err := s.store.GetUserBySessionHash(sha256Hex(token), time.Now())
	if err != nil {
		return model.User{}, false
	}
	return u, true
}

func (s *Service) Logout(token string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return
	}
	_ = s.store.DeleteWebSession(sha256Hex(token))
}

func (s *Service) issueSession(userID string) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	if err := s.store.CreateWebSession(sha256Hex(token), userID, time.Now().Add(sessionTTL)); err != nil {
		return "", err
	}
	return token, nil
}

func normalizeEmail(raw string) (string, error) {
	addr, err := mail.ParseAddress(strings.TrimSpace(raw))
	if err != nil || addr.Address == "" {
		return "", fmt.Errorf("invalid email address")
	}
	return strings.ToLower(addr.Address), nil
}

func randomDigits(n int) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		out[i] = '0' + (b[i] % 10)
	}
	return string(out), nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
