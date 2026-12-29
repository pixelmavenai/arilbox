package auth

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/secrets"
)

// RFC 6238 appendix B (SHA-1, 8 digits there; the last 6 digits here).
func TestTOTPCodeRFC6238(t *testing.T) {
	secret := []byte("12345678901234567890")
	for _, tc := range []struct {
		unix int64
		want string
	}{
		{59, "287082"}, {1111111109, "081804"}, {1111111111, "050471"},
		{1234567890, "005924"}, {2000000000, "279037"}, {20000000000, "353130"},
	} {
		if got := totpCode(secret, tc.unix/30); got != tc.want {
			t.Errorf("code at %d = %s, want %s", tc.unix, got, tc.want)
		}
	}
}

func TestMatchTOTP(t *testing.T) {
	secret := []byte("12345678901234567890")
	now := time.Unix(1111111111, 0)
	cur := totpStep(now)
	for name, tc := range map[string]struct {
		step, last int64
		ok         bool
	}{
		"current":       {cur, 0, true},
		"previous step": {cur - 1, 0, true},
		"next step":     {cur + 1, 0, true},
		"too old":       {cur - 2, 0, false},
		"too new":       {cur + 2, 0, false},
		"replayed":      {cur, cur, false},
		"after a later": {cur - 1, cur, false},
	} {
		step, ok := matchTOTP(secret, totpCode(secret, tc.step), now, tc.last)
		if ok != tc.ok || (ok && step != tc.step) {
			t.Errorf("%s: step %d ok %v", name, step, ok)
		}
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef"} {
		if _, ok := matchTOTP(secret, bad, now, 0); ok {
			t.Errorf("code %q accepted", bad)
		}
	}
}

func newTOTPService(t *testing.T) (*Service, *clock) {
	t.Helper()
	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	sealer, err := secrets.NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 29, 8, 0, 0, 0, time.UTC)}
	s, err := New(context.Background(), conn, Options{Params: testParams, Now: c.now, Sealer: sealer})
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

// enableTOTP sets up 2FA for the admin and returns the secret, the recovery
// codes and the session token used.
func enableTOTP(t *testing.T, s *Service, c *clock) ([]byte, []string, string) {
	t.Helper()
	ctx := context.Background()
	tok := setUp(t, s)
	u, _ := s.Session(ctx, tok)
	setup, err := s.BeginTOTP(ctx, u.ID, "admin@box")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := b32.DecodeString(setup.Secret)
	if err != nil || len(raw) != secretBytes {
		t.Fatalf("secret %q: %v", setup.Secret, err)
	}
	codes, err := s.EnableTOTP(ctx, u.ID, totpCode(raw, totpStep(c.now())), tok)
	if err != nil {
		t.Fatal(err)
	}
	c.add(30 * time.Second) // the next login needs a new code
	return raw, codes, tok
}

func TestTOTPSetupURI(t *testing.T) {
	s, _ := newTOTPService(t)
	tok := setUp(t, s)
	u, _ := s.Session(context.Background(), tok)
	setup, err := s.BeginTOTP(context.Background(), u.ID, "admin@box")
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse(setup.URI)
	if err != nil {
		t.Fatal(err)
	}
	q := uri.Query()
	if uri.Scheme != "otpauth" || uri.Host != "totp" || uri.Path != "/Arilbox:admin@box" ||
		q.Get("secret") != setup.Secret || q.Get("issuer") != "Arilbox" || q.Get("digits") != "6" || q.Get("period") != "30" {
		t.Errorf("uri = %s", setup.URI)
	}
	// The secret is stored sealed.
	var pending string
	if err := s.db.QueryRow(`SELECT totp_pending FROM users WHERE id = ?`, u.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(pending, setup.Secret) || !strings.HasPrefix(pending, "sealed:v1:") {
		t.Errorf("pending secret stored as %q", pending)
	}
}

func TestTOTPLogin(t *testing.T) {
	s, c := newTOTPService(t)
	ctx := context.Background()
	secret, codes, _ := enableTOTP(t, s, c)
	if len(codes) != RecoveryCodes {
		t.Fatalf("%d recovery codes", len(codes))
	}

	if _, _, err := s.Login(ctx, "admin", goodPassword, ""); !errors.Is(err, ErrTOTPRequired) {
		t.Errorf("no code: %v", err)
	}
	if _, _, err := s.Login(ctx, "admin", "wrong password!", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("wrong password: %v (must not reveal that 2FA is on)", err)
	}
	if _, _, err := s.Login(ctx, "admin", goodPassword, "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("wrong code: %v", err)
	}
	code := totpCode(secret, totpStep(c.now()))
	if _, _, err := s.Login(ctx, "admin", goodPassword, code[:3]+" "+code[3:]); err != nil {
		t.Fatalf("good code (with a space): %v", err)
	}
	if _, _, err := s.Login(ctx, "admin", goodPassword, code); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("replayed code: %v", err)
	}

	// A recovery code works once, in any case and without the dash.
	rc := strings.ToUpper(strings.ReplaceAll(codes[3], "-", ""))
	if _, _, err := s.Login(ctx, "admin", goodPassword, rc); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	if _, _, err := s.Login(ctx, "admin", goodPassword, codes[3]); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("reused recovery code: %v", err)
	}
	u, _, _ := s.Login(ctx, "admin", goodPassword, codes[4])
	st, err := s.TOTPStatus(ctx, u.ID)
	if err != nil || !st.Enabled || st.RecoveryCodesLeft != RecoveryCodes-2 {
		t.Errorf("status = %+v, %v", st, err)
	}
}

func TestTOTPEnableNeedsGoodCode(t *testing.T) {
	s, c := newTOTPService(t)
	ctx := context.Background()
	tok := setUp(t, s)
	u, _ := s.Session(ctx, tok)
	if _, err := s.EnableTOTP(ctx, u.ID, "123456", tok); !errors.Is(err, ErrTOTPNoSetup) {
		t.Errorf("enable without setup: %v", err)
	}
	setup, _ := s.BeginTOTP(ctx, u.ID, "admin")
	if _, err := s.EnableTOTP(ctx, u.ID, "000000", tok); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("wrong code: %v", err)
	}
	if st, _ := s.TOTPStatus(ctx, u.ID); st.Enabled {
		t.Error("enabled after a wrong code")
	}
	// Starting setup again replaces the secret: codes of the old one fail.
	old, _ := b32.DecodeString(setup.Secret)
	if _, err := s.BeginTOTP(ctx, u.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnableTOTP(ctx, u.ID, totpCode(old, totpStep(c.now())), tok); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("code of the replaced secret: %v", err)
	}
}

func TestTOTPEnableEndsOtherSessions(t *testing.T) {
	s, c := newTOTPService(t)
	ctx := context.Background()
	tok := setUp(t, s)
	_, other, err := s.Login(ctx, "admin", goodPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := s.Session(ctx, tok)
	setup, _ := s.BeginTOTP(ctx, u.ID, "admin")
	raw, _ := b32.DecodeString(setup.Secret)
	if _, err := s.EnableTOTP(ctx, u.ID, totpCode(raw, totpStep(c.now())), tok); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Session(ctx, other); !errors.Is(err, ErrNoSession) {
		t.Errorf("other session still valid: %v", err)
	}
	if _, err := s.Session(ctx, tok); err != nil {
		t.Errorf("own session ended: %v", err)
	}
	if _, err := s.BeginTOTP(ctx, u.ID, "admin"); !errors.Is(err, ErrTOTPEnabled) {
		t.Errorf("setup while enabled: %v", err)
	}
}

func TestTOTPDisableAndRegenerate(t *testing.T) {
	s, c := newTOTPService(t)
	ctx := context.Background()
	secret, codes, tok := enableTOTP(t, s, c)
	u, _ := s.Session(ctx, tok)

	fresh, err := s.RegenerateRecoveryCodes(ctx, u.ID, totpCode(secret, totpStep(c.now())))
	if err != nil {
		t.Fatal(err)
	}
	if fresh[0] == codes[0] {
		t.Error("recovery codes not replaced")
	}
	c.add(30 * time.Second)
	if _, err := s.RegenerateRecoveryCodes(ctx, u.ID, fresh[0]); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("regenerate with a recovery code: %v", err)
	}
	if err := s.DisableTOTP(ctx, u.ID, "wrong password!", fresh[0]); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("disable with a wrong password: %v", err)
	}
	if err := s.DisableTOTP(ctx, u.ID, goodPassword, codes[0]); !errors.Is(err, ErrInvalidCode) {
		t.Errorf("disable with an old recovery code: %v", err)
	}
	if err := s.DisableTOTP(ctx, u.ID, goodPassword, fresh[0]); err != nil {
		t.Fatalf("disable with a recovery code: %v", err)
	}
	if _, _, err := s.Login(ctx, "admin", goodPassword, ""); err != nil {
		t.Errorf("login after disable: %v", err)
	}
	if st, _ := s.TOTPStatus(ctx, u.ID); st.Enabled || st.RecoveryCodesLeft != 0 {
		t.Errorf("status after disable = %+v", st)
	}
}

func TestResetTOTP(t *testing.T) {
	s, c := newTOTPService(t)
	ctx := context.Background()
	enableTOTP(t, s, c)
	n, err := ResetTOTP(ctx, s.db)
	if err != nil || n != 1 {
		t.Fatalf("ResetTOTP = %d, %v", n, err)
	}
	if _, _, err := s.Login(ctx, "admin", goodPassword, ""); err != nil {
		t.Errorf("login after reset: %v", err)
	}
}

func TestTOTPWithoutSealer(t *testing.T) {
	s, _ := newService(t)
	tok := setUp(t, s)
	u, _ := s.Session(context.Background(), tok)
	if _, err := s.BeginTOTP(context.Background(), u.ID, "admin"); !errors.Is(err, ErrTOTPUnavailable) {
		t.Errorf("BeginTOTP without sealer: %v", err)
	}
}

func TestRecoveryCodesForm(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range newRecoveryCodes() {
		if len(c) != 11 || c[5] != '-' || len(normalizeCode(c)) != recoveryLen || seen[c] {
			t.Errorf("recovery code %q", c)
		}
		seen[c] = true
	}
}
