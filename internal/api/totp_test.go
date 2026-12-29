package api

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/auth"
)

// totpNow computes the current RFC 6238 code for a base32 secret (an
// independent implementation, so the test does not trust auth's).
func totpNow(t *testing.T, secret string, offset time.Duration) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(time.Now().Add(offset).Unix()/30))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	o := sum[19] & 0xf
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[o:o+4])&0x7fffffff)%1_000_000)
}

func decodeInto(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
}

// turnOn2FA enables 2FA through the API and returns the secret and the
// recovery codes.
func turnOn2FA(t *testing.T, f *apiFixture) (string, []string) {
	t.Helper()
	rec := f.req(t, "POST", "/api/v1/auth/totp/setup", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup = %d %s", rec.Code, rec.Body)
	}
	var setup auth.TOTPSetup
	decodeInto(t, rec, &setup)
	if !strings.HasPrefix(setup.URI, "otpauth://totp/Arilbox:admin@devbox?") {
		t.Errorf("uri = %s", setup.URI)
	}
	rec = f.req(t, "POST", "/api/v1/auth/totp/enable", `{"code":"`+totpNow(t, setup.Secret, 0)+`"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable = %d %s", rec.Code, rec.Body)
	}
	var codes recoveryCodesResponse
	decodeInto(t, rec, &codes)
	return setup.Secret, codes.RecoveryCodes
}

func login(t *testing.T, f *apiFixture, body string) *httptest.ResponseRecorder {
	t.Helper()
	return post(t, f.srv.Server, "/api/v1/auth/login", body, "")
}

func TestTOTPLoginFlowAPI(t *testing.T) {
	f := newAPIFixture(t)
	_, recovery := turnOn2FA(t, f)
	if rec := f.req(t, "GET", "/api/v1/auth/totp", "", false); !strings.Contains(rec.Body.String(), `"enabled":true,"recovery_codes_left":10`) {
		t.Errorf("status = %d %s", rec.Code, rec.Body)
	}

	rec := login(t, f, `{"username":"admin","password":"`+testPassword+`"}`)
	if rec.Code != http.StatusUnauthorized || decodeError(t, rec).Code != "totp_required" || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("login without code = %d %s", rec.Code, rec.Body)
	}
	rec = login(t, f, `{"username":"admin","password":"`+testPassword+`","code":"000000"}`)
	if rec.Code != http.StatusUnauthorized || decodeError(t, rec).Code != "invalid_code" {
		t.Fatalf("login with a wrong code = %d %s", rec.Code, rec.Body)
	}
	rec = login(t, f, `{"username":"admin","password":"`+testPassword+`","code":"`+recovery[0]+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("login with a recovery code = %d %s", rec.Code, rec.Body)
	}
	sessionCookie(t, rec)

	entries, _ := f.srv.audit.Recent(t.Context(), 20)
	var enabled, failed bool
	for _, e := range entries {
		enabled = enabled || (e.Action == "auth.totp_enable" && e.Status == 200)
		failed = failed || (e.Action == "auth.login_failed" && e.Username == "admin")
	}
	if !enabled || !failed {
		t.Errorf("audit (enable %v, failed login %v): %+v", enabled, failed, entries)
	}
}

func TestTOTPWrongCodesAreRateLimited(t *testing.T) {
	f := newAPIFixture(t)
	turnOn2FA(t, f)
	for i := range 5 {
		if rec := login(t, f, `{"username":"admin","password":"`+testPassword+`","code":"000000"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, rec.Code)
		}
	}
	if rec := login(t, f, `{"username":"admin","password":"`+testPassword+`","code":"000000"}`); rec.Code != http.StatusTooManyRequests {
		t.Errorf("6th wrong code = %d, want 429", rec.Code)
	}
}

func TestTOTPPasswordOnlyIsNotAFailure(t *testing.T) {
	f := newAPIFixture(t)
	turnOn2FA(t, f)
	for range 6 {
		if rec := login(t, f, `{"username":"admin","password":"`+testPassword+`"}`); rec.Code != http.StatusUnauthorized ||
			decodeError(t, rec).Code != "totp_required" {
			t.Fatalf("login without code = %d %s", rec.Code, rec.Body)
		}
	}
}

func TestTOTPDisableAPI(t *testing.T) {
	f := newAPIFixture(t)
	_, recovery := turnOn2FA(t, f)
	rec := f.req(t, "POST", "/api/v1/auth/totp/disable", `{"password":"wrong password!!","code":"`+recovery[1]+`"}`, true)
	if rec.Code != http.StatusBadRequest || decodeError(t, rec).Code != "wrong_password" {
		t.Errorf("disable with a wrong password = %d %s", rec.Code, rec.Body)
	}
	rec = f.req(t, "POST", "/api/v1/auth/totp/disable", `{"password":"`+testPassword+`","code":"`+recovery[1]+`"}`, true)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("disable = %d %s", rec.Code, rec.Body)
	}
	if rec := login(t, f, `{"username":"admin","password":"`+testPassword+`"}`); rec.Code != http.StatusOK {
		t.Errorf("login after disable = %d %s", rec.Code, rec.Body)
	}
	if rec := f.req(t, "POST", "/api/v1/auth/totp/recovery-codes", `{"code":"123456"}`, true); rec.Code != http.StatusConflict ||
		decodeError(t, rec).Code != "totp_not_enabled" {
		t.Errorf("recovery codes while off = %d %s", rec.Code, rec.Body)
	}
}

func TestTOTPEndpointsNeedSession(t *testing.T) {
	f := newAPIFixture(t)
	secret := createToken(t, f, `{"name":"ci"}`).Secret
	for _, rt := range []struct{ method, path string }{
		{"GET", "/api/v1/auth/totp"}, {"POST", "/api/v1/auth/totp/setup"}, {"POST", "/api/v1/auth/totp/enable"},
		{"POST", "/api/v1/auth/totp/disable"}, {"POST", "/api/v1/auth/totp/recovery-codes"},
	} {
		rec := bearer(t, f, rt.method, rt.path, `{}`, secret)
		if rec.Code != http.StatusForbidden || decodeError(t, rec).Code != "session_required" {
			t.Errorf("%s %s with token = %d %s", rt.method, rt.path, rec.Code, rec.Body)
		}
	}
}
