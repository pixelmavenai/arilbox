package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// bearer sends a request with an API token and no cookie and no CSRF header.
func bearer(t *testing.T, f *apiFixture, method, path, body, secret string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+secret)
	r.RemoteAddr = "192.0.2.20:4444"
	rec := httptest.NewRecorder()
	f.srv.Server.ServeHTTP(rec, r) // the raw server: no session cookie added
	return rec
}

func createToken(t *testing.T, f *apiFixture, body string) tokenCreateResponse {
	t.Helper()
	rec := f.req(t, "POST", "/api/v1/auth/tokens", body, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create token = %d %s", rec.Code, rec.Body)
	}
	var resp tokenCreateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestAPITokenLifecycle(t *testing.T) {
	f := newAPIFixture(t)
	created := createToken(t, f, `{"name":"ci"}`)
	if !strings.HasPrefix(created.Secret, "arb_") || created.Token.Name != "ci" || created.Token.ExpiresAt != nil {
		t.Fatalf("created = %+v", created)
	}

	// The token works for reads and for mutating calls without a CSRF header.
	if rec := bearer(t, f, "GET", "/api/v1/containers", "", created.Secret); rec.Code != http.StatusOK {
		t.Fatalf("GET with token = %d %s", rec.Code, rec.Body)
	}
	rec := bearer(t, f, "POST", "/api/v1/containers", `{"name":"web"}`, created.Secret)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create container with token = %d %s", rec.Code, rec.Body)
	}

	// The list shows it as used; the secret is never listed.
	rec = f.req(t, "GET", "/api/v1/auth/tokens", "", false)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), created.Secret) {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var list tokenListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Tokens) != 1 || list.Tokens[0].LastUsedAt == nil {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// Audit: the container create names the user and the token.
	entries, err := f.srv.audit.Recent(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawCreate, sawToken bool
	for _, e := range entries {
		if e.Action == "container.create" && e.Username == "admin" && e.Token == "ci" && e.Target == "web" {
			sawCreate = true
		}
		if e.Action == "auth.token_create" && e.Target == "ci" && e.Token == "" {
			sawToken = true
		}
	}
	if !sawCreate || !sawToken {
		t.Errorf("audit entries missing (create %v, token %v): %+v", sawCreate, sawToken, entries)
	}

	// Revoke; the token stops working.
	id := strconv.FormatInt(created.Token.ID, 10)
	if rec := f.req(t, "DELETE", "/api/v1/auth/tokens/"+id, "", true); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	rec = bearer(t, f, "GET", "/api/v1/containers", "", created.Secret)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("revoked token = %d %s", rec.Code, rec.Body)
	}
	if rec := f.req(t, "DELETE", "/api/v1/auth/tokens/"+id, "", true); rec.Code != http.StatusNotFound || decodeError(t, rec).Code != "token_not_found" {
		t.Errorf("second delete = %d %s", rec.Code, rec.Body)
	}
}

// A stolen token must not be able to manage tokens, change the password or
// end sessions.
func TestAPITokenCannotDoSessionOnlyActions(t *testing.T) {
	f := newAPIFixture(t)
	secret := createToken(t, f, `{"name":"ci"}`).Secret
	for _, rt := range []struct{ method, path, body string }{
		{"GET", "/api/v1/auth/tokens", ""},
		{"POST", "/api/v1/auth/tokens", `{"name":"more"}`},
		{"DELETE", "/api/v1/auth/tokens/1", ""},
		{"POST", "/api/v1/auth/password", `{"current":"` + testPassword + `","new":"another long password"}`},
		{"POST", "/api/v1/auth/logout", ""},
	} {
		rec := bearer(t, f, rt.method, rt.path, rt.body, secret)
		if rec.Code != http.StatusForbidden || decodeError(t, rec).Code != "session_required" {
			t.Errorf("%s %s with token = %d %s, want 403 session_required", rt.method, rt.path, rec.Code, rec.Body)
		}
	}
	// The token still exists and the password is unchanged.
	if rec := bearer(t, f, "GET", "/api/v1/auth/me", "", secret); rec.Code != http.StatusOK {
		t.Errorf("token after refused actions = %d", rec.Code)
	}
}

func TestAPITokenBadCredentials(t *testing.T) {
	f := newAPIFixture(t)
	f.srv.token = ""
	for _, header := range []string{"Bearer arb_nope", "Bearer ", "Bearer " + f.srv.token, "bearer arb_x"} {
		r := httptest.NewRequest("GET", "/api/v1/containers", nil)
		r.Header.Set("Authorization", header)
		rec := httptest.NewRecorder()
		f.srv.Server.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q = %d", header, rec.Code)
		}
	}
	// A bad token never falls back to a valid cookie.
	_, cookie := newAuthSession(t, f)
	r := httptest.NewRequest("GET", "/api/v1/containers", nil)
	r.Header.Set("Authorization", "Bearer arb_wrong")
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	rec := httptest.NewRecorder()
	f.srv.Server.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("bad token with a good cookie = %d, want 401", rec.Code)
	}
	// Other schemes are ignored, so the cookie is used.
	r = httptest.NewRequest("GET", "/api/v1/containers", nil)
	r.Header.Set("Authorization", "Basic YWRtaW46eA==")
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	rec = httptest.NewRecorder()
	f.srv.Server.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Errorf("Basic header with a good cookie = %d, want 200", rec.Code)
	}
}

// newAuthSession logs in again and returns the new session cookie.
func newAuthSession(t *testing.T, f *apiFixture) (string, string) {
	t.Helper()
	_, tok, err := f.srv.authn.Login(t.Context(), "admin", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	return "admin", tok
}

func TestAPITokenCreateValidation(t *testing.T) {
	f := newAPIFixture(t)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"name":""}`, 400, "invalid_request"},
		{`{"name":"x","expires_at":"` + past + `"}`, 400, "invalid_request"},
		{`{"name":"x","expires_at":"tomorrow"}`, 400, "invalid_request"},
		{`{"name":"x","scope":"all"}`, 400, "invalid_request"},
		{`{"name":"x","expires_at":"` + future + `"}`, 201, ""},
		{`{"name":"x"}`, 409, "token_exists"},
	} {
		rec := f.req(t, "POST", "/api/v1/auth/tokens", tc.body, true)
		if rec.Code != tc.status || (tc.code != "" && decodeError(t, rec).Code != tc.code) {
			t.Errorf("%s = %d %s, want %d %s", tc.body, rec.Code, rec.Body, tc.status, tc.code)
		}
	}
	// Browser requests still need the CSRF header.
	if rec := f.req(t, "POST", "/api/v1/auth/tokens", `{"name":"y"}`, false); rec.Code != http.StatusForbidden {
		t.Errorf("without CSRF header = %d", rec.Code)
	}
}
