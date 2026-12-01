package catalog

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// sealedPrefix marks a sealed value (format version 1).
const sealedPrefix = "sealed:v1:"

// Sealer encrypts secret app settings at rest (SPEC §11.2) with
// AES-256-GCM. The associated data binds a value to its app and key, so a
// sealed value cannot be moved to another setting.
type Sealer struct {
	aead cipher.AEAD
}

// NewSealer returns a Sealer for a 32-byte key.
func NewSealer(key []byte) (*Sealer, error) {
	if len(key) != 32 {
		return nil, errors.New("secret key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: aead}, nil
}

// LoadOrCreateKey reads the 32-byte key at path, creating it (mode 0600)
// with random bytes if it does not exist. An existing key file must be a
// regular file of exactly 32 bytes with no group or other access.
func LoadOrCreateKey(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		nf, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create secret key: %w", err)
		}
		if _, err := nf.Write(key); err != nil {
			_ = nf.Close()
			return nil, fmt.Errorf("write secret key: %w", err)
		}
		if err := nf.Close(); err != nil {
			return nil, fmt.Errorf("write secret key: %w", err)
		}
		return key, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open secret key: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() != 32 || st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("secret key %s must be a 32-byte file with mode 0600", path)
	}
	key := make([]byte, 32)
	if _, err := f.Read(key); err != nil {
		return nil, fmt.Errorf("read secret key: %w", err)
	}
	return key, nil
}

func aad(app, key string) []byte { return []byte(app + "\x00" + key) }

// Seal encrypts value for setting key of app.
func (s *Sealer) Seal(app, key, value string) string {
	nonce := make([]byte, s.aead.NonceSize())
	_, _ = rand.Read(nonce)
	ct := s.aead.Seal(nonce, nonce, []byte(value), aad(app, key))
	return sealedPrefix + base64.StdEncoding.EncodeToString(ct)
}

// Open decrypts a value sealed for setting key of app.
func (s *Sealer) Open(app, key, sealed string) (string, error) {
	b64, ok := strings.CutPrefix(sealed, sealedPrefix)
	if !ok {
		return "", errors.New("not a sealed value")
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) < s.aead.NonceSize() {
		return "", errors.New("malformed sealed value")
	}
	n := s.aead.NonceSize()
	pt, err := s.aead.Open(nil, raw[:n], raw[n:], aad(app, key))
	if err != nil {
		return "", fmt.Errorf("open sealed setting %s of %s: %w", key, app, err)
	}
	return string(pt), nil
}
