package db

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenMemoryMigrates(t *testing.T) {
	ctx := context.Background()
	conn, err := OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	for _, table := range []string{"jobs", "job_events", "containers", "users", "sessions", "audit_log", "schema_migrations"} {
		var n int
		err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n)
		if err != nil || n != 1 {
			t.Errorf("table %s: n=%d err=%v", table, n, err)
		}
	}
	var fk int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Errorf("foreign_keys = %d, %v; want 1", fk, err)
	}
}

func TestOpenFileIsIdempotentAndWAL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sub", "arilbox.db")
	for i := range 2 {
		conn, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("open #%d: %v", i+1, err)
		}
		var mode string
		if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
			t.Errorf("journal_mode = %q, %v; want wal", mode, err)
		}
		var versions int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
			t.Fatal(err)
		}
		entries, err := fs.Glob(migrations, "migrations/*.sql")
		if err != nil {
			t.Fatal(err)
		}
		if want := len(entries); versions != want {
			t.Errorf("open #%d: %d migrations recorded, want %d", i+1, versions, want)
		}
		_ = conn.Close()
	}
	st, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		t.Errorf("db dir mode = %o, want 700", perm)
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "arilbox.db")
	conn, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO schema_migrations VALUES (999, ?)`, FormatTime(time.Now())); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if _, err := Open(ctx, path); !errors.Is(err, ErrTooNew) {
		t.Fatalf("error = %v, want ErrTooNew", err)
	}
}

func TestTimeRoundTrip(t *testing.T) {
	in := time.Date(2026, 11, 30, 12, 34, 56, 789, time.FixedZone("x", 4*3600))
	got, err := ParseTime(FormatTime(in))
	if err != nil || !got.Equal(in) || got.Location() != time.UTC {
		t.Fatalf("round trip = %v (%v), %v", got, got.Location(), err)
	}
	if _, err := ParseTime("yesterday"); err == nil {
		t.Fatal("ParseTime accepted garbage")
	}
}

func TestOpenRestrictsFileModes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "arilbox.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	conn, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = conn.Close() }()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if got := st.Mode().Perm(); got != 0o600 {
			t.Errorf("%s mode = %v, want 0600", filepath.Base(p), got)
		}
	}
}

func TestTimeFormatSortsAsText(t *testing.T) {
	base := time.Date(2026, 11, 30, 8, 0, 5, 0, time.UTC)
	times := []time.Time{base, base.Add(500 * time.Millisecond), base.Add(time.Second), base.Add(1)}
	for i := range times {
		for j := range times {
			a, b := FormatTime(times[i]), FormatTime(times[j])
			if (a < b) != times[i].Before(times[j]) {
				t.Errorf("text order of %s and %s does not match time order", a, b)
			}
		}
	}
	for _, s := range []string{FormatTime(base.Add(500 * time.Millisecond)), "2026-11-30T08:00:05.5Z", "2026-11-30T08:00:05Z"} {
		if _, err := ParseTime(s); err != nil {
			t.Errorf("ParseTime(%q): %v", s, err)
		}
	}
}
