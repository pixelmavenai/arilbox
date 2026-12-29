package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/audit"
	"github.com/pixelmavenai/arilbox/internal/auth"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/secrets"
)

const testPassword = "correct horse battery"

// fastParams keep argon2 cheap in tests.
var fastParams = auth.Params{MemoryKiB: 64, Time: 1, Threads: 1}

// testServer wraps a Server and sends a valid admin session cookie with
// every request that has none. Use .Server.ServeHTTP for anonymous requests.
type testServer struct {
	*Server
	token string
	authn *auth.Service
	audit *audit.Log
}

func (ts *testServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie(SessionCookie); err != nil && ts.token != "" {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: ts.token})
	}
	ts.Server.ServeHTTP(w, r)
}

// newAuth returns an auth service on conn; with setup=true the admin exists
// and a session token is returned.
func newAuth(t *testing.T, conn *sql.DB, setup bool) (*auth.Service, string) {
	t.Helper()
	sealer, err := secrets.NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := auth.New(context.Background(), conn, auth.Options{Params: fastParams, Sealer: sealer})
	if err != nil {
		t.Fatal(err)
	}
	if !setup {
		return svc, ""
	}
	name, _ := core.ParseUsername("admin")
	_, tok, err := svc.Setup(context.Background(), svc.SetupToken(), name, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	return svc, tok
}

func memDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// authFixture is a server with auth but no admin yet.
func authFixture(t *testing.T, now func() time.Time) *testServer {
	t.Helper()
	conn := memDB(t)
	svc, _ := newAuth(t, conn, false)
	al := audit.New(conn, nil)
	s := New(Options{Host: fakeHost{info: testHostInfo}, Auth: svc, Audit: al, Limiter: auth.NewLimiter(now)})
	return &testServer{Server: s, authn: svc, audit: al}
}

func post(t *testing.T, h http.Handler, path, body string, cookie string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set(CSRFHeader, "1")
	r.RemoteAddr = "192.0.2.10:5555"
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			return c
		}
	}
	t.Fatalf("no %s cookie in response (status %d)", SessionCookie, rec.Code)
	return nil
}

func TestProtectedRoutesNeedSession(t *testing.T) {
	f := newAPIFixture(t)
	f.srv.token = ""
	routes := []struct{ method, path string }{
		{"GET", "/api/v1/host"}, {"GET", "/api/v1/host/capabilities"},
		{"GET", "/api/v1/auth/me"}, {"POST", "/api/v1/auth/logout"}, {"POST", "/api/v1/auth/password"},
		{"GET", "/api/v1/containers"}, {"POST", "/api/v1/containers"}, {"GET", "/api/v1/containers/web"},
		{"DELETE", "/api/v1/containers/web"}, {"POST", "/api/v1/containers/web/start"},
		{"POST", "/api/v1/containers/web/stop"}, {"POST", "/api/v1/containers/web/restart"},
		{"GET", "/api/v1/jobs"}, {"GET", "/api/v1/jobs/01a22b77-1e6a-7c1d-89fe-1849fd433728"},
		{"GET", "/api/v1/jobs/01a22b77-1e6a-7c1d-89fe-1849fd433728/events"},
	}
	for _, rt := range routes {
		for _, cookie := range []string{"", "not-a-session"} {
			r := httptest.NewRequest(rt.method, rt.path, strings.NewReader(`{}`))
			r.Header.Set(CSRFHeader, "1")
			if cookie != "" {
				r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
			}
			rec := httptest.NewRecorder()
			f.srv.ServeHTTP(rec, r)
			if rec.Code != http.StatusUnauthorized || decodeError(t, rec).Code != "unauthorized" {
				t.Errorf("%s %s (cookie %q) = %d %s, want 401 unauthorized", rt.method, rt.path, cookie, rec.Code, rec.Body)
			}
		}
	}
	for _, open := range []string{"/api/v1/health", "/api/v1/setup"} {
		if rec := do(t, f.srv, "GET", open); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200 without a session", open, rec.Code)
		}
	}
}

func TestNoAuthServiceMeansNoAccess(t *testing.T) {
	s := New(Options{Host: fakeHost{info: testHostInfo}})
	rec := do(t, s, "GET", "/api/v1/host")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestSetupFlow(t *testing.T) {
	ts := authFixture(t, nil)
	h := ts.Server
	if rec := do(t, h, "GET", "/api/v1/setup"); !strings.Contains(rec.Body.String(), `"needed":true`) {
		t.Fatalf("setup status = %s", rec.Body)
	}
	tok := ts.authn.SetupToken()
	body := func(token, user, pw string) string {
		b, _ := json.Marshal(setupRequest{Token: token, Username: user, Password: pw})
		return string(b)
	}

	r := httptest.NewRequest(http.MethodPost, "/api/v1/setup", strings.NewReader(body(tok, "admin", testPassword)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden || decodeError(t, rec).Code != "csrf_failed" {
		t.Errorf("setup without CSRF header = %d %s", rec.Code, rec.Body)
	}

	for _, tc := range []struct {
		body, code string
		status     int
	}{
		{body("wrong", "admin", testPassword), "invalid_setup_token", 403},
		{body(tok, "Admin!", testPassword), "invalid_name", 400},
		{body(tok, "admin", "short"), "weak_password", 400},
		{`{"token":"x","extra":1}`, "invalid_request", 400},
	} {
		rec := post(t, h, "/api/v1/setup", tc.body, "")
		if rec.Code != tc.status || decodeError(t, rec).Code != tc.code {
			t.Errorf("setup %s = %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}

	rec = post(t, h, "/api/v1/setup", body(tok, "admin", testPassword), "")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"username":"admin"`) {
		t.Fatalf("setup = %d %s", rec.Code, rec.Body)
	}
	c := sessionCookie(t, rec)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie flags = %+v, want HttpOnly Secure SameSite=Strict Path=/", c)
	}
	if strings.Contains(rec.Body.String(), c.Value) {
		t.Error("session token in response body")
	}
	me := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	me.AddCookie(c)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, me)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"username":"admin"`) {
		t.Errorf("me after setup = %d %s", rec.Code, rec.Body)
	}
	if rec := post(t, h, "/api/v1/setup", body(tok, "other", testPassword), ""); rec.Code != http.StatusConflict ||
		decodeError(t, rec).Code != "setup_not_needed" {
		t.Errorf("second setup = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/v1/setup"); !strings.Contains(rec.Body.String(), `"needed":false`) {
		t.Errorf("setup status after = %s", rec.Body)
	}
}

func TestLoginLogoutAndAudit(t *testing.T) {
	ts := authFixture(t, nil)
	name, _ := core.ParseUsername("admin")
	if _, _, err := ts.authn.Setup(context.Background(), ts.authn.SetupToken(), name, testPassword); err != nil {
		t.Fatal(err)
	}
	h := ts.Server

	rec := post(t, h, "/api/v1/auth/login", `{"username":"admin","password":"wrong password"}`, "")
	if rec.Code != http.StatusUnauthorized || decodeError(t, rec).Code != "invalid_credentials" {
		t.Fatalf("bad login = %d %s", rec.Code, rec.Body)
	}
	rec = post(t, h, "/api/v1/auth/login", `{"username":"my secret pw","password":"x"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad login 2 = %d", rec.Code)
	}

	rec = post(t, h, "/api/v1/auth/login", `{"username":"admin","password":"`+testPassword+`"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body)
	}
	tok := sessionCookie(t, rec).Value

	rec = post(t, h, "/api/v1/auth/logout", "", tok)
	if rec.Code != http.StatusNoContent || sessionCookie(t, rec).MaxAge >= 0 {
		t.Fatalf("logout = %d, cookie not cleared", rec.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: tok})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("me after logout = %d", rec.Code)
	}

	entries, err := ts.audit.Recent(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Action+"/"+e.Username)
		if e.Remote != "192.0.2.10" || e.RequestID == "" {
			t.Errorf("entry %+v lacks remote or request ID", e)
		}
	}
	want := "auth.logout/admin auth.login/admin auth.login_failed/ auth.login_failed/admin"
	if strings.Join(got, " ") != want {
		t.Errorf("audit = %q, want %q", strings.Join(got, " "), want)
	}
}

func TestLoginRateLimit(t *testing.T) {
	now := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	ts := authFixture(t, func() time.Time { return now })
	for i := range 5 {
		if rec := post(t, ts.Server, "/api/v1/auth/login", `{"username":"admin","password":"wrong password"}`, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i+1, rec.Code)
		}
	}
	rec := post(t, ts.Server, "/api/v1/auth/login", `{"username":"admin","password":"`+testPassword+`"}`, "")
	if rec.Code != http.StatusTooManyRequests || decodeError(t, rec).Code != "rate_limited" {
		t.Fatalf("6th attempt = %d %s, want 429 rate_limited", rec.Code, rec.Body)
	}
	if ra := rec.Header().Get("Retry-After"); ra != "900" {
		t.Errorf("Retry-After = %q, want 900", ra)
	}
}

func TestChangePasswordViaAPI(t *testing.T) {
	f := newAPIFixture(t)
	if rec := f.req(t, "POST", "/api/v1/auth/password", `{"current":"nope nope nope","new":"another long password"}`, true); rec.Code != http.StatusBadRequest ||
		decodeError(t, rec).Code != "wrong_password" {
		t.Errorf("wrong current = %d %s", rec.Code, rec.Body)
	}
	if rec := f.req(t, "POST", "/api/v1/auth/password", `{"current":"`+testPassword+`","new":"short"}`, true); rec.Code != http.StatusBadRequest ||
		decodeError(t, rec).Code != "weak_password" {
		t.Errorf("weak new = %d %s", rec.Code, rec.Body)
	}
	if rec := f.req(t, "POST", "/api/v1/auth/password", `{"current":"`+testPassword+`","new":"another long password"}`, true); rec.Code != http.StatusNoContent {
		t.Errorf("change = %d %s", rec.Code, rec.Body)
	}
	if rec := f.req(t, "GET", "/api/v1/auth/me", "", false); rec.Code != http.StatusOK {
		t.Errorf("own session ended by password change: %d", rec.Code)
	}
}

func TestMutatingCallsAreAudited(t *testing.T) {
	f := newAPIFixture(t)
	if rec := f.req(t, "POST", "/api/v1/containers", `{"name":"web"}`, true); rec.Code != http.StatusAccepted {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	f.req(t, "POST", "/api/v1/containers/nope/start", "", true)
	entries, err := f.srv.audit.Recent(context.Background(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("audit entries = %+v", entries)
	}
	for i, want := range []audit.Entry{
		{Username: "admin", Action: "container.start", Target: "nope", Status: 404},
		{Username: "admin", Action: "container.create", Target: "web", Status: 202},
	} {
		e := entries[i]
		if e.Username != want.Username || e.Action != want.Action || e.Target != want.Target || e.Status != want.Status {
			t.Errorf("entry %d = %+v, want %+v", i, e, want)
		}
	}
}
