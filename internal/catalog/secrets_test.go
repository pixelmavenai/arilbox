package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	key, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 || st.Size() != 32 {
		t.Errorf("key file mode %v size %d", st.Mode(), st.Size())
	}
	again, err := LoadOrCreateKey(path)
	if err != nil || string(again) != string(key) {
		t.Fatalf("reload = %v", err)
	}
	s, _ := NewSealer(key)
	sealed := s.Seal("cloud", "TOKEN", "hunter2-secret")
	if !strings.HasPrefix(sealed, sealedPrefix) || strings.Contains(sealed, "hunter2") {
		t.Errorf("sealed = %q", sealed)
	}
	if s.Seal("cloud", "TOKEN", "hunter2-secret") == sealed {
		t.Error("sealing is deterministic (nonce reused)")
	}
	if got, err := s.Open("cloud", "TOKEN", sealed); err != nil || got != "hunter2-secret" {
		t.Errorf("Open = %q, %v", got, err)
	}
	for name, open := range map[string]func() (string, error){
		"other app":  func() (string, error) { return s.Open("other", "TOKEN", sealed) },
		"other key":  func() (string, error) { return s.Open("cloud", "PASSWORD", sealed) },
		"tampered":   func() (string, error) { return s.Open("cloud", "TOKEN", sealed[:len(sealed)-4]+"AAA=") },
		"plain text": func() (string, error) { return s.Open("cloud", "TOKEN", "hunter2") },
	} {
		if _, err := open(); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	other, _ := NewSealer(make([]byte, 32))
	if _, err := other.Open("cloud", "TOKEN", sealed); err == nil {
		t.Error("opened with another key")
	}

	_ = os.Chmod(path, 0o644)
	if _, err := LoadOrCreateKey(path); err == nil {
		t.Error("world-readable key accepted")
	}
	if _, err := NewSealer([]byte("short")); err == nil {
		t.Error("short key accepted")
	}
}
