package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/core"
)

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const testAppTOML = `
id = "ollama"
version = "1.2.0"
category = "ai"
[name]
en = "Ollama"
[description]
en = "Local models"
[runtime]
type = "oci"
base = "app-runner-debian13"
image = "docker.io/ollama/ollama@` + testDigest + `"
[resources]
cores = 4
memory_mb = 8192
disk_gb = 20
gpu = "required"
[[volumes]]
name = "models"
mount = "/root/.ollama"
size_gb = 100
backup = true
[[ports]]
name = "api"
internal = 11434
[[settings]]
key = "KEEP"
label = { en = "Keep loaded" }
type = "select"
options = ["5m", "1h"]
default = "5m"
[[settings]]
key = "TOKEN"
label = { en = "Token" }
type = "secret"
generate = true
[health]
http = "http://127.0.0.1:11434/api/tags"
timeout_s = 60
`

type fakeApps struct {
	got     catalog.InstallRequest
	updated core.ContainerName
	removed struct {
		name core.ContainerName
		keep bool
	}
	err  error
	list []catalog.App
}

func (f *fakeApps) Install(_ context.Context, req catalog.InstallRequest) (string, error) {
	f.got = req
	return "job-install", f.err
}

func (f *fakeApps) Update(_ context.Context, name core.ContainerName) (string, error) {
	f.updated = name
	return "job-update", f.err
}

func (f *fakeApps) Uninstall(_ context.Context, name core.ContainerName, keep bool) (string, error) {
	f.removed.name, f.removed.keep = name, keep
	return "job-uninstall", f.err
}

func (f *fakeApps) List(context.Context) ([]catalog.App, error) { return f.list, f.err }

func newAppsAPI(t *testing.T) (*apiFixture, *fakeApps) {
	t.Helper()
	f := newAPIFixture(t)
	c, err := catalog.Load(fstest.MapFS{
		"apps/ollama/app.toml": {Data: []byte(testAppTOML)},
		"apps/ollama/icon.svg": {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	apps := &fakeApps{}
	f.srv.catalog = func() *catalog.Catalog { return c }
	f.srv.apps = apps
	f.srv.mux = http.NewServeMux()
	f.srv.routes()
	return f, apps
}

func TestCatalogEndpoints(t *testing.T) {
	f, _ := newAppsAPI(t)
	rec := f.req(t, http.MethodGet, "/api/v1/catalog", "", false)
	var list struct {
		Apps []map[string]any `json:"apps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Apps) != 1 {
		t.Fatalf("GET /catalog = %d %s", rec.Code, rec.Body)
	}
	a := list.Apps[0]
	if a["id"] != "ollama" || a["name"] != "Ollama" || a["gpu"] != "required" || a["has_icon"] != true {
		t.Errorf("summary = %v", a)
	}

	rec = f.req(t, http.MethodGet, "/api/v1/catalog/ollama", "", false)
	var d struct {
		Settings []map[string]any `json:"settings"`
		Volumes  []map[string]any `json:"volumes"`
		Images   []string         `json:"images"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || len(d.Settings) != 2 || len(d.Volumes) != 1 || len(d.Images) != 1 {
		t.Fatalf("GET /catalog/ollama = %d %s", rec.Code, rec.Body)
	}
	if d.Settings[0]["type"] != "select" || d.Settings[0]["default"] != "5m" || d.Settings[1]["generate"] != true {
		t.Errorf("settings = %v", d.Settings)
	}

	rec = f.req(t, http.MethodGet, "/api/v1/catalog/ollama/icon", "", false)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("icon: %d %v", rec.Code, rec.Header())
	}
	for path, code := range map[string]string{
		"/api/v1/catalog/nope":      "app_not_found",
		"/api/v1/catalog/nope/icon": "app_not_found",
	} {
		rec := f.req(t, http.MethodGet, path, "", false)
		if rec.Code != http.StatusNotFound || decodeError(t, rec).Code != code {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestAppEndpoints(t *testing.T) {
	f, apps := newAppsAPI(t)
	rec := f.req(t, http.MethodPost, "/api/v1/apps", `{"app_id":"ollama","name":"ai","settings":{"KEEP":"1h","N":3}}`, true)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "job-install") {
		t.Fatalf("install = %d %s", rec.Code, rec.Body)
	}
	if apps.got.AppID != "ollama" || apps.got.Name.String() != "ai" || apps.got.Settings["KEEP"] != "1h" || apps.got.Settings["N"] != float64(3) {
		t.Errorf("install request = %+v", apps.got)
	}

	rec = f.req(t, http.MethodPost, "/api/v1/apps/ai/update", "", true)
	if rec.Code != http.StatusAccepted || apps.updated.String() != "ai" {
		t.Errorf("update = %d %s", rec.Code, rec.Body)
	}
	rec = f.req(t, http.MethodDelete, "/api/v1/apps/ai?keep_data=true", "", true)
	if rec.Code != http.StatusAccepted || apps.removed.name.String() != "ai" || !apps.removed.keep {
		t.Errorf("uninstall = %d %+v", rec.Code, apps.removed)
	}

	m, _ := catalog.Parse([]byte(testAppTOML))
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	apps.list = []catalog.App{{
		Name: "ai", AppID: "ollama", Version: "1.0.0", Manifest: m, URL: "http://10.88.0.5:11434/",
		Settings: map[string]string{"KEEP": "1h"}, InstalledAt: now, UpdatedAt: now,
		State: arilxc.StateRunning, IPv4: []string{"10.88.0.5"}, Health: catalog.HealthHealthy,
		AvailableVersion: "1.2.0", UpdateAvailable: true,
	}}
	rec = f.req(t, http.MethodGet, "/api/v1/apps", "", false)
	var list struct {
		Apps []map[string]any `json:"apps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Apps) != 1 {
		t.Fatalf("GET /apps = %d %s", rec.Code, rec.Body)
	}
	if a := list.Apps[0]; a["app_name"] != "Ollama" || a["health"] != "healthy" || a["update_available"] != true || a["url"] != "http://10.88.0.5:11434/" {
		t.Errorf("app = %v", a)
	}
}

func TestAppEndpointErrors(t *testing.T) {
	f, apps := newAppsAPI(t)
	tests := []struct {
		name, method, path, body string
		csrf                     bool
		err                      error
		status                   int
		code                     string
	}{
		{"no csrf", "POST", "/api/v1/apps", `{"app_id":"ollama","name":"ai"}`, false, nil, 403, "csrf_failed"},
		{"bad name", "POST", "/api/v1/apps", `{"app_id":"ollama","name":"AI"}`, true, nil, 400, "invalid_name"},
		{"unknown field", "POST", "/api/v1/apps", `{"app_id":"ollama","name":"ai","gpu":true}`, true, nil, 400, "invalid_request"},
		{"unknown app", "POST", "/api/v1/apps", `{"app_id":"x","name":"ai"}`, true, catalog.ErrAppNotFound, 404, "app_not_found"},
		{"bad settings", "POST", "/api/v1/apps", `{"app_id":"ollama","name":"ai"}`, true, catalog.ErrInvalidSettings, 400, "invalid_settings"},
		{"no memory", "POST", "/api/v1/apps", `{"app_id":"ollama","name":"ai"}`, true, catalog.ErrInsufficient, 400, "insufficient_resources"},
		{"not installed", "POST", "/api/v1/apps/ai/update", "", true, catalog.ErrNotInstalled, 404, "app_not_installed"},
		{"up to date", "POST", "/api/v1/apps/ai/update", "", true, catalog.ErrUpToDate, 409, "app_up_to_date"},
		{"bad keep_data", "DELETE", "/api/v1/apps/ai?keep_data=maybe", "", true, nil, 400, "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			apps.err = tt.err
			if tt.err != nil {
				apps.err = fmt.Errorf("wrapped: %w", tt.err)
			}
			rec := f.req(t, tt.method, tt.path, tt.body, tt.csrf)
			if rec.Code != tt.status || decodeError(t, rec).Code != tt.code {
				t.Errorf("%d %s, want %d %s", rec.Code, rec.Body, tt.status, tt.code)
			}
		})
	}
}
