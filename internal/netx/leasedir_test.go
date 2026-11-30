package netx

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureOwnedCreatesDirWithMode(t *testing.T) {
	lease := filepath.Join(t.TempDir(), "dnsmasq", "br0.leases")
	if err := ensureOwned(lease, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("ensureOwned: %v", err)
	}
	st, err := os.Stat(filepath.Dir(lease))
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Mode().Perm(); got != leaseDirMode {
		t.Errorf("dir mode = %v, want %v", got, leaseDirMode)
	}
}

func TestEnsureOwnedFixesExistingDirMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dnsmasq")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lease := filepath.Join(dir, "br0.leases")
	if err := os.WriteFile(lease, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureOwned(lease, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("ensureOwned: %v", err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != leaseDirMode {
		t.Errorf("dir mode = %v, want %v", st.Mode().Perm(), leaseDirMode)
	}
}

func TestEnsureOwnedRefusesSymlinks(t *testing.T) {
	t.Run("dir", func(t *testing.T) {
		base := t.TempDir()
		if err := os.Symlink(t.TempDir(), filepath.Join(base, "dnsmasq")); err != nil {
			t.Fatal(err)
		}
		if err := ensureOwned(filepath.Join(base, "dnsmasq", "br0.leases"), os.Getuid(), os.Getgid()); err == nil {
			t.Fatal("ensureOwned accepted a symlinked dnsmasq dir")
		}
	})
	t.Run("lease file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dnsmasq")
		if err := os.Mkdir(dir, leaseDirMode); err != nil {
			t.Fatal(err)
		}
		lease := filepath.Join(dir, "br0.leases")
		if err := os.Symlink("/etc/passwd", lease); err != nil {
			t.Fatal(err)
		}
		if err := ensureOwned(lease, os.Getuid(), os.Getgid()); err == nil {
			t.Fatal("ensureOwned accepted a symlinked lease file")
		}
	})
}
