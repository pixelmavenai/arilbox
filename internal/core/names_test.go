package core

import (
	"errors"
	"strings"
	"testing"
)

func TestParseContainerName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"single letter", "a", true},
		{"typical", "web-01", true},
		{"digits after letter", "ai2", true},
		{"max length 63", "a" + strings.Repeat("b", 62), true},
		{"too long 64", "a" + strings.Repeat("b", 63), false},
		{"empty", "", false},
		{"leading digit", "1web", false},
		{"leading dash", "-web", false},
		{"trailing dash", "web-", false},
		{"uppercase", "Web", false},
		{"underscore", "my_box", false},
		{"dot", "my.box", false},
		{"slash traversal", "../etc", false},
		{"space", "my box", false},
		{"newline", "web\n", false},
		{"reserved arilbox", "arilbox", false},
		{"reserved host", "host", false},
		{"reserved default", "default", false},
		{"reserved as prefix ok", "hosted", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := ParseContainerName(tt.in)
			if tt.ok {
				if err != nil {
					t.Fatalf("ParseContainerName(%q) error = %v, want nil", tt.in, err)
				}
				if n.String() != tt.in || n.IsZero() {
					t.Fatalf("got %q (zero=%v), want %q", n.String(), n.IsZero(), tt.in)
				}
				return
			}
			if !errors.Is(err, ErrInvalidName) {
				t.Fatalf("ParseContainerName(%q) error = %v, want ErrInvalidName", tt.in, err)
			}
			if !n.IsZero() {
				t.Fatalf("invalid name returned non-zero value %q", n.String())
			}
		})
	}
}

func TestParseSnapshotName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"letters", "before-upgrade", true},
		{"leading digit", "2026-11-30", true},
		{"dots and underscores", "v1.2_pre", true},
		{"max length 63", "a" + strings.Repeat("b", 62), true},
		{"too long 64", "a" + strings.Repeat("b", 63), false},
		{"empty", "", false},
		{"leading dot", ".hidden", false},
		{"leading dash", "-x", false},
		{"uppercase", "Snap", false},
		{"slash", "a/b", false},
		{"at sign", "pool@snap", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := ParseSnapshotName(tt.in)
			if tt.ok {
				if err != nil || n.String() != tt.in {
					t.Fatalf("ParseSnapshotName(%q) = %q, %v; want %q, nil", tt.in, n.String(), err, tt.in)
				}
				return
			}
			if !errors.Is(err, ErrInvalidName) {
				t.Fatalf("ParseSnapshotName(%q) error = %v, want ErrInvalidName", tt.in, err)
			}
		})
	}
}

func TestParseUsername(t *testing.T) {
	for _, ok := range []string{"a", "admin", "ops_team-1", "a" + strings.Repeat("b", 31)} {
		if u, err := ParseUsername(ok); err != nil || u.String() != ok {
			t.Errorf("ParseUsername(%q) = %q, %v", ok, u, err)
		}
	}
	for _, bad := range []string{"", "Admin", "1admin", "_a", "a b", "a@b", "a" + strings.Repeat("b", 32), "ädmin"} {
		if _, err := ParseUsername(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ParseUsername(%q) error = %v, want ErrInvalidName", bad, err)
		}
	}
}

func TestParseVolumeName(t *testing.T) {
	for _, ok := range []string{"a", "data", "db-1", "a" + strings.Repeat("b", 31)} {
		if _, err := ParseVolumeName(ok); err != nil {
			t.Errorf("ParseVolumeName(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Data", "1a", "a_b", "a-", "a" + strings.Repeat("b", 32), "a/b"} {
		if _, err := ParseVolumeName(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ParseVolumeName(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
}

func TestParseMountPath(t *testing.T) {
	for _, ok := range []string{"/srv/data", "/var/lib/postgresql", "/data", "/opt/app-1/v2.0", "/devices", "/runner"} {
		if p, err := ParseMountPath(ok); err != nil || p.String() != ok {
			t.Errorf("ParseMountPath(%q) = %q, %v", ok, p, err)
		}
	}
	for _, bad := range []string{
		"", "/", "srv", "/srv/", "//srv", "/srv//x", "/srv/../etc", "/srv/./x", "/a b", "/a\nb", "/a,b",
		"/proc", "/proc/x", "/sys/fs", "/dev", "/dev/shm", "/run", "/run/x", "/" + strings.Repeat("a", 255),
	} {
		if _, err := ParseMountPath(bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("ParseMountPath(%q) = %v, want ErrInvalidName", bad, err)
		}
	}
}
