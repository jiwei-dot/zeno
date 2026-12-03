package agentcred

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"sync"
)

// Identity is the only user a container credential may act as.
type Identity struct {
	UserID   string
	TenantID string
}

// Store keeps hashes of container credentials. The raw token is returned once, to the container.
type Store struct {
	mu   sync.Mutex
	byID map[string]Identity
}

func New() *Store {
	return &Store{byID: map[string]Identity{}}
}

// Issue returns a new credential bound to one user and one tenant.
func (s *Store) Issue(userID, tenantID string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	s.mu.Lock()
	s.byID[hex.EncodeToString(sum[:])] = Identity{UserID: userID, TenantID: tenantID}
	s.mu.Unlock()
	return token, nil
}

// Lookup resolves a credential. Callers must not fall back to a caller-supplied user id.
func (s *Store) Lookup(token string) (Identity, bool) {
	if token == "" {
		return Identity{}, false
	}
	sum := sha256.Sum256([]byte(token))
	s.mu.Lock()
	id, ok := s.byID[hex.EncodeToString(sum[:])]
	s.mu.Unlock()
	return id, ok
}

// Revoke drops a credential when its container stops.
func (s *Store) Revoke(token string) {
	if token == "" {
		return
	}
	sum := sha256.Sum256([]byte(token))
	s.mu.Lock()
	delete(s.byID, hex.EncodeToString(sum[:]))
	s.mu.Unlock()
}
