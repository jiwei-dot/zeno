package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const versionPrefix = "zeno1."

// Box seals provider API keys with AES-256-GCM.
// The additional data is the tenant id and provider id, so a ciphertext
// cannot be moved under another tenant or provider and still open.
type Box struct {
	key [32]byte
}

// Load reads a 32-byte master key from path, creating it with mode 0600 if needed.
// The file must live outside the data directory that holds ciphertext.
func Load(path string) (*Box, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		raw = make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return nil, err
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, path); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("master key %s must be 32 bytes", path)
	}
	var key [32]byte
	copy(key[:], raw)
	return &Box{key: key}, nil
}

// Sealed reports whether s is a ciphertext produced by this package.
func Sealed(s string) bool {
	return strings.HasPrefix(s, versionPrefix)
}

// Seal encrypts plaintext. Empty plaintext stays empty.
func (b *Box) Seal(tenantID, providerID, plaintext string) (string, error) {
	if plaintext == "" || Sealed(plaintext) {
		return plaintext, nil
	}
	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	aad := []byte(tenantID + "\x00" + providerID)
	out := gcm.Seal(nonce, nonce, []byte(plaintext), aad)
	return versionPrefix + base64.RawStdEncoding.EncodeToString(out), nil
}

// Open decrypts a value from Seal. Plaintext only exists in the returned string.
func (b *Box) Open(tenantID, providerID, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if !Sealed(sealed) {
		return "", fmt.Errorf("value is not sealed")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(sealed, versionPrefix))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(b.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", fmt.Errorf("ciphertext too short")
	}
	nonce, ct := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	aad := []byte(tenantID + "\x00" + providerID)
	plain, err := gcm.Open(nil, nonce, ct, aad)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
