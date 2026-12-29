//go:build lxc_integration

package tests

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/secrets"
)

// webApp is a tiny test app: busybox httpd serving /etc on port 8080 from
// the volume-backed /srv working directory. healthPath picks what the health
// check fetches, so a version can be made to fail.
func webApp(version, healthPath string) string {
	return `
id = "it-web"
version = "` + version + `"
category = "dev"
[name]
en = "Test web ` + version + `"
[description]
en = "busybox httpd for integration tests"
[runtime]
type = "oci"
base = "app-runner-debian13"
image = "` + busyboxImage + `"
command = ["httpd", "-f", "-p", "8080", "-h", "/etc"]
[resources]
cores = 1
memory_mb = 256
disk_gb = 2
gpu = "none"
[[volumes]]
name = "data"
mount = "/srv"
size_gb = 1
[[ports]]
name = "web"
internal = 8080
[[settings]]
key = "TOKEN"
label = { en = "Token" }
type = "secret"
generate = true
[health]
http = "http://127.0.0.1:8080` + healthPath + `"
timeout_s = 30
`
}

func loadCatalog(t *testing.T, manifest string) *catalog.Catalog {
	t.Helper()
	c, err := catalog.Load(fstest.MapFS{"apps/it-web/app.toml": {Data: []byte(manifest)}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestAppInstallUpdateRollback is the M5 app acceptance test on real LXC,
// ZFS and Podman: install (template build included), a failed update rolls
// back automatically, a good update succeeds, uninstall removes everything.
func TestAppInstallUpdateRollback(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	tpl := testName(t) // destroyed last: the app is a clone of it
	var cat atomic.Pointer[catalog.Catalog]
	cat.Store(loadCatalog(t, webApp("1.0.0", "/hostname")))
	sealer, err := secrets.NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	apps := catalog.NewApps(catalog.Options{
		Catalog: func() *catalog.Catalog { return cat.Load() }, Containers: e.svc, Backend: e.backend,
		Storage: e.storage, Jobs: e.runner, Store: catalog.NewStore(e.conn), Sealer: sealer, Pool: testPool,
		Template: containers.TemplateSpec{
			Name: tpl, Builder: testName(t), Pool: testPool, Steps: catalog.AppRunnerSteps(),
			From: arilxc.Template{Distro: "debian", Release: "13"},
		},
	})
	name := testName(t)
	wait := func(what string, id string, err error, d time.Duration) jobs.Job {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return e.wait(t, id, d)
	}

	id, err := apps.Install(ctx, catalog.InstallRequest{AppID: "it-web", Name: name})
	if j := wait("install", id, err, 30*time.Minute); j.Status != jobs.StatusSucceeded {
		t.Fatalf("install: %s %s at %s: %s", j.Status, j.ErrorCode, j.ErrorStep, j.Error)
	}
	app, err := apps.Get(ctx, name)
	if err != nil || app.Health != catalog.HealthHealthy || app.Version != "1.0.0" || app.URL == "" {
		t.Fatalf("after install: %+v, %v", app, err)
	}
	t.Logf("installed at %s", app.URL)
	// The env file holds the generated secret and is root-only.
	if got := strings.TrimSpace(execOK(t, e.backend, name, "stat", "-c", "%a", "/etc/arilbox-app/it-web.env")); got != "600" {
		t.Errorf("env file mode = %s", got)
	}
	// Data written to the volume survives the rollback below.
	execOK(t, e.backend, name, "sh", "-c", "echo kept > /var/lib/arilbox-app/data/marker")

	// 1.1.0 never becomes healthy: rolled back to 1.0.0 automatically.
	cat.Store(loadCatalog(t, webApp("1.1.0", "/missing")))
	id, err = apps.Update(ctx, name)
	j := wait("update 1.1.0", id, err, 10*time.Minute)
	if j.Status != jobs.StatusFailed || j.ErrorCode != "app_unhealthy" {
		t.Fatalf("failed update: %s %s %s", j.Status, j.ErrorCode, j.Error)
	}
	for range 20 { // the restored container may still be starting its service
		if app, _ = apps.Get(ctx, name); app.Health == catalog.HealthHealthy {
			break
		}
		time.Sleep(3 * time.Second)
	}
	if app.Version != "1.0.0" || app.Health != catalog.HealthHealthy || app.State != arilxc.StateRunning {
		t.Errorf("after rollback: version %s, health %s, state %s", app.Version, app.Health, app.State)
	}
	if unit := execOK(t, e.backend, name, "cat", "/etc/containers/systemd/app-it-web.container"); !strings.Contains(unit, "it-web 1.0.0") {
		t.Errorf("unit after rollback is not 1.0.0's:\n%s", unit)
	}
	if got := strings.TrimSpace(execOK(t, e.backend, name, "cat", "/var/lib/arilbox-app/data/marker")); got != "kept" {
		t.Errorf("volume after rollback: %q", got)
	}

	// 1.2.0 is healthy.
	cat.Store(loadCatalog(t, webApp("1.2.0", "/passwd")))
	id, err = apps.Update(ctx, name)
	if j := wait("update 1.2.0", id, err, 10*time.Minute); j.Status != jobs.StatusSucceeded {
		t.Fatalf("good update: %s %s %s", j.Status, j.ErrorCode, j.Error)
	}
	if app, _ := apps.Get(ctx, name); app.Version != "1.2.0" || app.Health != catalog.HealthHealthy {
		t.Errorf("after update: %+v", app)
	}

	id, err = apps.Uninstall(ctx, name, false)
	if j := wait("uninstall", id, err, 5*time.Minute); j.Status != jobs.StatusSucceeded {
		t.Fatalf("uninstall: %s %s", j.Status, j.Error)
	}
	if list, _ := apps.List(ctx); len(list) != 0 {
		t.Errorf("apps left: %+v", list)
	}
}
