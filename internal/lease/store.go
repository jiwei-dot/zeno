package lease

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// Identity binds an ephemeral runtime token to exactly one user, thread, and engine profile.
type Identity struct {
	UserID    string
	ThreadID  string
	ProfileID string
}

// Store issues and verifies opaque random bearer tokens for MCP and API proxy calls.
// Only SHA-256 digests are retained in memory.
type Store struct {
	mu     sync.RWMutex
	tokens map[[32]byte]Identity
}

func NewStore() *Store {
	return &Store{
		tokens: make(map[[32]byte]Identity),
	}
}

// Issue creates a 32-byte random hex token bound to id.
func (s *Store) Issue(id Identity) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(token))

	s.mu.Lock()
	s.tokens[sum] = id
	s.mu.Unlock()
	return token, nil
}

// Lookup resolves a bearer token to its bound Identity.
func (s *Store) Lookup(token string) (Identity, bool) {
	if token == "" {
		return Identity{}, false
	}
	sum := sha256.Sum256([]byte(token))
	s.mu.RLock()
	id, ok := s.tokens[sum]
	s.mu.RUnlock()
	return id, ok
}

// Revoke invalidates a previously issued token.
func (s *Store) Revoke(token string) {
	if token == "" {
		return
	}
	sum := sha256.Sum256([]byte(token))
	s.mu.Lock()
	delete(s.tokens, sum)
	s.mu.Unlock()
}
