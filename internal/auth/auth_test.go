package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
)

// testParams keep hashing fast in tests; production uses DefaultParams.
var testParams = Params{MemoryKiB: 64, Time: 1, Threads: 1}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newService(t *testing.T) (*Service, *clock) {
	t.Helper()
	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	c := &clock{t: time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)}
	s, err := New(context.Background(), conn, Options{Params: testParams, Now: c.now})
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func user(t *testing.T, s string) core.Username {
	t.Helper()
	u, err := core.ParseUsername(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

const goodPassword = "correct horse battery"

func setUp(t *testing.T, s *Service) string {
	t.Helper()
	_, tok, err := s.Setup(context.Background(), s.SetupToken(), user(t, "admin"), goodPassword)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	return tok
}

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword(goodPassword, testParams)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Errorf("hash = %q", h)
	}
	if h2, _ := HashPassword(goodPassword, testParams); h2 == h {
		t.Error("two hashes of the same password are equal (salt not random)")
	}
	for pw, want := range map[string]bool{goodPassword: true, "wrong password!!": false, "": false, strings.Repeat("x", MaxPasswordLen+1): false} {
		if ok, err := VerifyPassword(h, pw); err != nil || ok != want {
			t.Errorf("VerifyPassword(%.20q) = %v, %v; want %v", pw, ok, err, want)
		}
	}
	if p := DefaultParams(); p != (Params{MemoryKiB: 65536, Time: 3, Threads: 1}) {
		t.Errorf("DefaultParams = %+v, want the SPEC §12 values", p)
	}
}

func TestVerifyRejectsBadHashes(t *testing.T) {
	for _, h := range []string{
		"", "plain", "$argon2i$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=18$m=64,t=1,p=1$c2FsdHNhbHQ$a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=0,t=1,p=1$c2FsdHNhbHQ$a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=99999999,t=1,p=1$c2FsdHNhbHQ$a2V5a2V5a2V5a2V5a2V5",
		"$argon2id$v=19$m=64,t=1,p=1$!!$a2V5a2V5a2V5a2V5a2V5",
	} {
		if _, err := VerifyPassword(h, "x"); !errors.Is(err, ErrBadHash) {
			t.Errorf("VerifyPassword(%q) error = %v, want ErrBadHash", h, err)
		}
	}
}

func TestValidatePassword(t *testing.T) {
	for pw, ok := range map[string]bool{
		"twelve chars": true, "short": false, "ünïcödé-pässwörd": true, "\xff\xfe invalid utf8 here": false,
		strings.Repeat("a", MaxPasswordLen): true, strings.Repeat("a", MaxPasswordLen+1): false,
		"elevenchars": false,
	} {
		if err := ValidatePassword(pw); (err == nil) != ok {
			t.Errorf("ValidatePassword(%.20q) = %v, want ok=%v", pw, err, ok)
		}
	}
}

func TestSetupFlow(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	tok := s.SetupToken()
	if len(tok) != 43 {
		t.Fatalf("setup token %q, want 43 base64url chars", tok)
	}
	if needed, _ := s.SetupNeeded(ctx); !needed {
		t.Fatal("SetupNeeded = false before setup")
	}
	if _, _, err := s.Setup(ctx, "wrong", user(t, "admin"), goodPassword); !errors.Is(err, ErrInvalidSetupToken) {
		t.Errorf("wrong token: %v", err)
	}
	if _, _, err := s.Setup(ctx, tok, user(t, "admin"), "short"); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("weak password: %v", err)
	}
	if _, _, err := s.Setup(ctx, tok, core.Username{}, goodPassword); !errors.Is(err, core.ErrInvalidName) {
		t.Errorf("empty username: %v", err)
	}
	u, sess, err := s.Setup(ctx, tok, user(t, "admin"), goodPassword)
	if err != nil || u.Username != "admin" || sess == "" {
		t.Fatalf("Setup = %+v, %q, %v", u, sess, err)
	}
	if s.SetupToken() != "" {
		t.Error("setup token not consumed")
	}
	if _, _, err := s.Setup(ctx, tok, user(t, "other"), goodPassword); !errors.Is(err, ErrSetupNotNeeded) {
		t.Errorf("second setup: %v", err)
	}
	if got, err := s.Session(ctx, sess); err != nil || got.Username != "admin" {
		t.Errorf("Session(setup session) = %+v, %v", got, err)
	}
}

func TestConcurrentSetupCreatesOneUser(t *testing.T) {
	s, _ := newService(t)
	tok := s.SetupToken()
	var wg sync.WaitGroup
	var mu sync.Mutex
	succeeded := 0
	for i := range 8 {
		name := user(t, "admin"+string(rune('a'+i)))
		wg.Go(func() {
			if _, _, err := s.Setup(context.Background(), tok, name, goodPassword); err == nil {
				mu.Lock()
				succeeded++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if succeeded != 1 {
		t.Fatalf("%d setups succeeded, want 1", succeeded)
	}
}

func TestNewAfterSetupHasNoToken(t *testing.T) {
	s, _ := newService(t)
	setUp(t, s)
	s2, err := New(context.Background(), s.db, Options{Params: testParams})
	if err != nil {
		t.Fatal(err)
	}
	if s2.SetupToken() != "" {
		t.Error("setup token issued although a user exists")
	}
}

func TestLogin(t *testing.T) {
	s, _ := newService(t)
	setUp(t, s)
	ctx := context.Background()
	for _, tc := range []struct{ user, pw string }{{"admin", "wrong password"}, {"nobody", goodPassword}, {"", ""}} {
		if _, _, err := s.Login(ctx, tc.user, tc.pw, ""); !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("Login(%q, %q) error = %v, want ErrInvalidCredentials", tc.user, tc.pw, err)
		}
	}
	u, tok, err := s.Login(ctx, "admin", goodPassword, "")
	if err != nil || u.Username != "admin" || tok == "" {
		t.Fatalf("Login = %+v, %q, %v", u, tok, err)
	}
	if err := s.Logout(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, tok); !errors.Is(err, ErrNoSession) {
		t.Errorf("Session after logout: %v", err)
	}
}

func TestSessionStoresOnlyHash(t *testing.T) {
	s, _ := newService(t)
	tok := setUp(t, s)
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, tok).Scan(&n); err != nil || n != 0 {
		t.Errorf("raw token found in sessions table (n=%d, err=%v)", n, err)
	}
}

func TestSessionTimeouts(t *testing.T) {
	ctx := context.Background()
	t.Run("idle", func(t *testing.T) {
		s, c := newService(t)
		tok := setUp(t, s)
		c.add(IdleTimeout - time.Minute)
		if _, err := s.Session(ctx, tok); err != nil {
			t.Fatalf("before idle timeout: %v", err)
		}
		c.add(IdleTimeout - time.Minute) // refreshed above, so still valid
		if _, err := s.Session(ctx, tok); err != nil {
			t.Fatalf("activity did not refresh idle timer: %v", err)
		}
		c.add(IdleTimeout)
		if _, err := s.Session(ctx, tok); !errors.Is(err, ErrNoSession) {
			t.Fatalf("after idle timeout: %v", err)
		}
	})
	t.Run("absolute", func(t *testing.T) {
		s, c := newService(t)
		tok := setUp(t, s)
		for elapsed := time.Duration(0); elapsed < AbsoluteTimeout-time.Hour; elapsed += time.Hour {
			c.add(time.Hour)
			if _, err := s.Session(ctx, tok); err != nil {
				t.Fatalf("at %v: %v", elapsed, err)
			}
		}
		c.add(2 * time.Hour)
		if _, err := s.Session(ctx, tok); !errors.Is(err, ErrNoSession) {
			t.Fatalf("after absolute timeout: %v", err)
		}
	})
	t.Run("bad tokens", func(t *testing.T) {
		s, _ := newService(t)
		for _, bad := range []string{"", strings.Repeat("a", 200), "not-a-session"} {
			if _, err := s.Session(ctx, bad); !errors.Is(err, ErrNoSession) {
				t.Errorf("Session(%.10q) = %v", bad, err)
			}
		}
	})
}

func TestLoginPrunesExpiredSessions(t *testing.T) {
	s, c := newService(t)
	setUp(t, s)
	c.add(IdleTimeout + time.Minute)
	if _, _, err := s.Login(context.Background(), "admin", goodPassword, ""); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil || n != 1 {
		t.Errorf("sessions after prune = %d, %v; want 1", n, err)
	}
}

func TestChangePassword(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	keep := setUp(t, s)
	_, other, err := s.Login(ctx, "admin", goodPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := s.Session(ctx, keep)
	const newPassword = "a new long password"
	if err := s.ChangePassword(ctx, u.ID, "wrong password", newPassword, keep); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("wrong current: %v", err)
	}
	if err := s.ChangePassword(ctx, u.ID, goodPassword, "short", keep); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("weak new: %v", err)
	}
	if err := s.ChangePassword(ctx, u.ID, goodPassword, newPassword, keep); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, keep); err != nil {
		t.Errorf("own session ended: %v", err)
	}
	if _, err := s.Session(ctx, other); !errors.Is(err, ErrNoSession) {
		t.Errorf("other session survived: %v", err)
	}
	if _, _, err := s.Login(ctx, "admin", goodPassword, ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Error("old password still works")
	}
	if _, _, err := s.Login(ctx, "admin", newPassword, ""); err != nil {
		t.Errorf("new password: %v", err)
	}
}

func TestLimiter(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)}
	l := NewLimiter(c.now)
	for i := range 5 {
		if _, ok := l.Allow("192.0.2.1"); !ok {
			t.Fatalf("attempt %d refused", i+1)
		}
		l.Fail("192.0.2.1")
		c.add(time.Minute)
	}
	retry, ok := l.Allow("192.0.2.1")
	if ok || retry != 10*time.Minute {
		t.Fatalf("after 5 failures: ok=%v retry=%v, want refused for 10m", ok, retry)
	}
	if _, ok := l.Allow("192.0.2.2"); !ok {
		t.Error("other address refused")
	}
	c.add(retry)
	if _, ok := l.Allow("192.0.2.1"); !ok {
		t.Error("still refused after the oldest failure expired")
	}
	l.Success("192.0.2.1")
	if len(l.fails) != 0 {
		t.Errorf("Success left state: %v", l.fails)
	}
}

func TestLimiterIsBounded(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)}
	l := NewLimiter(c.now)
	l.maxKeys = 3
	for _, k := range []string{"a", "b", "c", "d", "e"} {
		l.Fail(k)
		c.add(time.Second)
	}
	if len(l.fails) != 3 {
		t.Fatalf("tracked %d keys, want 3", len(l.fails))
	}
	if _, ok := l.fails["e"]; !ok {
		t.Error("newest key evicted")
	}
}
