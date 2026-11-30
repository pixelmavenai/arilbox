package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/hostinfo"
)

type fakeHost struct {
	info hostinfo.Info
	err  error
}

func (f fakeHost) Read(ctx context.Context) (hostinfo.Info, error) { return f.info, f.err }

func (f fakeHost) Stats(context.Context, time.Duration) (hostinfo.Stats, error) {
	return hostinfo.Stats{CPUPercent: 12.345, MemoryTotalBytes: 64 << 30, MemoryAvailableBytes: 16 << 30, Load: [3]float64{0.5, 1, 1.5}}, f.err
}

func (f fakeHost) Capabilities(ctx context.Context) (hostinfo.Capabilities, error) {
	return hostinfo.Capabilities{ZFS: true, CgroupV2: true}, f.err
}

var testHostInfo = hostinfo.Info{
	Hostname:         "devbox",
	OS:               "Debian GNU/Linux 13 (trixie)",
	Kernel:           "6.12.48+deb13-amd64",
	UptimeSeconds:    3600,
	CPUCores:         16,
	MemoryTotalBytes: 64 << 30,
}

// newTestServer returns a server whose requests carry an admin session.
func newTestServer(t *testing.T, host HostReader) (*testServer, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	conn := memDB(t)
	svc, tok := newAuth(t, conn, true)
	s := New(Options{
		Logger:  slog.New(slog.NewJSONHandler(&logs, nil)),
		Host:    host,
		Auth:    svc,
		Version: "v0.1.0-test",
	})
	return &testServer{Server: s, token: tok, authn: svc}, &logs
}

func do(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) errorDetail {
	t.Helper()
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

func TestHealth(t *testing.T) {
	s, _ := newTestServer(t, fakeHost{})
	rec := do(t, s, http.MethodGet, "/api/v1/health")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"status":"ok"}` {
		t.Errorf("body = %s", got)
	}
}

func TestHost(t *testing.T) {
	s, _ := newTestServer(t, fakeHost{info: testHostInfo})
	rec := do(t, s, http.MethodGet, "/api/v1/host")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"hostname":           "devbox",
		"os":                 "Debian GNU/Linux 13 (trixie)",
		"kernel":             "6.12.48+deb13-amd64",
		"uptime_s":           float64(3600),
		"cpu_cores":          float64(16),
		"memory_total_bytes": float64(64 << 30),
		"platform_version":   "v0.1.0-test",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("body (-want +got):\n%s", diff)
	}
}

func TestHostReadError(t *testing.T) {
	s, logs := newTestServer(t, fakeHost{err: errors.New("read /proc/meminfo: secret-ish detail")})
	rec := do(t, s, http.MethodGet, "/api/v1/host")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if e := decodeError(t, rec); e.Code != "internal_error" {
		t.Errorf("code = %q, want internal_error", e.Code)
	}
	if strings.Contains(rec.Body.String(), "meminfo") {
		t.Error("internal error details leaked into response")
	}
	id := rec.Header().Get(RequestIDHeader)
	if !strings.Contains(logs.String(), "meminfo") || !strings.Contains(logs.String(), id) {
		t.Error("error details and request ID should be logged")
	}
}

func TestRoutingErrors(t *testing.T) {
	tests := []struct {
		name      string
		method    string
		path      string
		status    int
		code      string
		wantAllow string
	}{
		{"unknown api path", http.MethodGet, "/api/v1/nope", http.StatusNotFound, "not_found", ""},
		{"api root", http.MethodGet, "/api", http.StatusNotFound, "not_found", ""},
		{"post to the UI", http.MethodPost, "/", http.StatusMethodNotAllowed, "method_not_allowed", "GET, HEAD"},
		{"wrong method", http.MethodPost, "/api/v1/host", http.StatusMethodNotAllowed, "method_not_allowed", "GET, HEAD"},
		{"delete health", http.MethodDelete, "/api/v1/health", http.StatusMethodNotAllowed, "method_not_allowed", "GET, HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := newTestServer(t, fakeHost{info: testHostInfo})
			rec := do(t, s, tt.method, tt.path)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d", rec.Code, tt.status)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
			if e := decodeError(t, rec); e.Code != tt.code || e.Message == "" {
				t.Errorf("error = %+v, want code %q", e, tt.code)
			}
			if got := rec.Header().Get("Allow"); got != tt.wantAllow {
				t.Errorf("Allow = %q, want %q", got, tt.wantAllow)
			}
		})
	}
}

func TestPathCleaningRedirect(t *testing.T) {
	s, _ := newTestServer(t, fakeHost{info: testHostInfo})
	rec := do(t, s, http.MethodGet, "/api/v1/../v1/host")
	// The mux's status code for path cleaning has changed between Go versions.
	if rec.Code != http.StatusMovedPermanently && rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want 301 or 307", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/api/v1/host" {
		t.Errorf("Location = %q", loc)
	}
}

func TestRecoverMiddleware(t *testing.T) {
	s, logs := newTestServer(t, fakeHost{})
	s.mux.HandleFunc("GET /api/v1/test-panic", func(http.ResponseWriter, *http.Request) {
		panic("kaboom")
	})
	rec := do(t, s, http.MethodGet, "/api/v1/test-panic")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if e := decodeError(t, rec); e.Code != "internal_error" {
		t.Errorf("code = %q", e.Code)
	}
	if strings.Contains(rec.Body.String(), "kaboom") {
		t.Error("panic value leaked into response")
	}
	if !strings.Contains(logs.String(), "kaboom") || !strings.Contains(logs.String(), "handler panic") {
		t.Error("panic not logged")
	}
}

func TestRecoverReraisesAbortHandler(t *testing.T) {
	s, _ := newTestServer(t, fakeHost{})
	s.mux.HandleFunc("GET /api/v1/test-abort", func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	})
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Fatalf("recovered %v, want http.ErrAbortHandler", v)
		}
	}()
	do(t, s, http.MethodGet, "/api/v1/test-abort")
	t.Fatal("ErrAbortHandler was swallowed")
}

func TestCommonHeadersAndRequestID(t *testing.T) {
	s, logs := newTestServer(t, fakeHost{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health?token=abc", nil)
	req.Header.Set(RequestIDHeader, "client-chosen")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)

	id := rec.Header().Get(RequestIDHeader)
	if len(id) != 32 || id == "client-chosen" {
		t.Errorf("request ID = %q, want 32 hex chars generated by the server", id)
	}
	for k, v := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Cache-Control":          "no-store",
	} {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if !strings.Contains(logs.String(), id) {
		t.Error("access log missing request ID")
	}
	if strings.Contains(logs.String(), "token=abc") {
		t.Error("query string must not be logged")
	}

	other := do(t, s, http.MethodGet, "/api/v1/health").Header().Get(RequestIDHeader)
	if other == id {
		t.Error("request IDs must be unique")
	}
}

func TestHostStats(t *testing.T) {
	s, _ := newTestServer(t, fakeHost{})
	rec := do(t, s, http.MethodGet, "/api/v1/host/stats")
	want := `{"cpu_percent":12.3,"memory_total_bytes":68719476736,"memory_available_bytes":17179869184,"load":[0.5,1,1.5]}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("stats = %d %s", rec.Code, rec.Body)
	}
}

func TestServeUI(t *testing.T) {
	ui := fstest.MapFS{
		"index.html":          {Data: []byte("<!doctype html><title>app</title>")},
		"assets/app-1a2b.js":  {Data: []byte("console.log(1)")},
		"assets/app-1a2b.css": {Data: []byte("body{}")},
		".gitkeep":            {Data: []byte("")},
	}
	s := New(Options{Host: fakeHost{info: testHostInfo}, UI: ui})
	for _, tc := range []struct {
		path, wantBody, wantType, wantCache string
	}{
		{"/", "<!doctype html><title>app</title>", "text/html; charset=utf-8", "no-store"},
		{"/containers/web", "<!doctype html><title>app</title>", "text/html; charset=utf-8", "no-store"},
		{"/.gitkeep", "<!doctype html><title>app</title>", "text/html; charset=utf-8", "no-store"},
		{"/../../etc/passwd", "<!doctype html><title>app</title>", "text/html; charset=utf-8", "no-store"},
		{"/assets/app-1a2b.js", "console.log(1)", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		{"/assets/app-1a2b.css", "body{}", "text/css; charset=utf-8", "public, max-age=31536000, immutable"},
	} {
		rec := do(t, s, http.MethodGet, tc.path)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.wantBody {
			t.Errorf("GET %s = %d %q", tc.path, rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); ct != tc.wantType {
			t.Errorf("GET %s Content-Type = %q, want %q", tc.path, ct, tc.wantType)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != tc.wantCache {
			t.Errorf("GET %s Cache-Control = %q, want %q", tc.path, cc, tc.wantCache)
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self';") ||
			!strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("GET %s CSP = %q", tc.path, csp)
		}
	}
	// API paths are never answered by the UI.
	if rec := do(t, s, http.MethodGet, "/api/v1/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown API path = %d", rec.Code)
	}
}

func TestUINotBuilt(t *testing.T) {
	for _, ui := range []fs.FS{nil, fstest.MapFS{".gitkeep": {}}} {
		s := New(Options{Host: fakeHost{info: testHostInfo}, UI: ui})
		rec := do(t, s, http.MethodGet, "/")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "not built") {
			t.Errorf("UI %v: GET / = %d %q", ui, rec.Code, rec.Body)
		}
	}
}
