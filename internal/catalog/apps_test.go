package catalog

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/secrets"
	"github.com/pixelmavenai/arilbox/internal/storage/storagetest"
)

const (
	digestV1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	digestV2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func webManifest(version, digest string) string {
	return `
id = "web"
version = "` + version + `"
category = "dev"
[name]
en = "Web"
[description]
en = "A test web server"
[runtime]
type = "oci"
base = "app-runner-debian13"
image = "docker.io/library/busybox@` + digest + `"
command = ["httpd", "-f", "-p", "8080"]
[resources]
cores = 1
memory_mb = 256
disk_gb = 2
gpu = "optional"
[[volumes]]
name = "data"
mount = "/srv"
size_gb = 1
[[ports]]
name = "web"
internal = 8080
[[settings]]
key = "GREETING"
label = { en = "Greeting" }
type = "string"
default = "hello"
[[settings]]
key = "API_KEY"
label = { en = "API key" }
type = "secret"
generate = true
[health]
http = "http://127.0.0.1:8080/"
timeout_s = 5
`
}

const gpuManifest = `
id = "gpu-only"
version = "1.0.0"
category = "ai"
[name]
en = "GPU only"
[description]
en = "Needs a GPU"
[runtime]
type = "oci"
base = "app-runner-debian13"
image = "docker.io/library/busybox@` + digestV1 + `"
[resources]
cores = 1
memory_mb = 256
disk_gb = 2
gpu = "required"
[[ports]]
name = "web"
internal = 8080
[health]
http = "http://127.0.0.1:8080/"
timeout_s = 5
`

type execLog struct {
	mu    sync.Mutex
	calls []execCall
}

type execCall struct {
	cmd   []string
	stdin string
}

func (l *execLog) find(sub string) []execCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []execCall
	for _, c := range l.calls {
		if strings.Contains(strings.Join(c.cmd, " "), sub) {
			out = append(out, c)
		}
	}
	return out
}

type appsFixture struct {
	apps       *Apps
	mock       *arilxc.Mock
	storage    *storagetest.Fake
	runner     *jobs.Runner
	containers *containers.Service
	store      *Store
	catalog    atomic.Pointer[Catalog]
	gpu        atomic.Bool
	failHealth atomic.Bool
	execs      *execLog
}

func catalogOf(t *testing.T, manifests ...string) *Catalog {
	t.Helper()
	fsys := fstest.MapFS{}
	for _, m := range manifests {
		p, err := Parse([]byte(m))
		if err != nil {
			t.Fatal(err)
		}
		fsys["apps/"+p.ID+"/app.toml"] = &fstest.MapFile{Data: []byte(m)}
	}
	c, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newAppsFixture(t *testing.T) *appsFixture {
	t.Helper()
	ctx := context.Background()
	conn, err := db.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	runner := jobs.NewRunner(jobs.NewSQLStore(conn), jobs.Options{CompensateTimeout: 5 * time.Second})
	rctx, cancel := context.WithCancel(ctx)
	runner.Start(rctx)
	t.Cleanup(func() { cancel(); runner.Wait() })

	f := &appsFixture{mock: arilxc.NewMock(), storage: storagetest.New(), runner: runner, store: NewStore(conn), execs: &execLog{}}
	f.catalog.Store(catalogOf(t, webManifest("1.0.0", digestV1), gpuManifest))
	f.mock.SetExec(func(_ core.ContainerName, cmd []string, stdin []byte) (arilxc.ExecOutput, error) {
		f.execs.mu.Lock()
		f.execs.calls = append(f.execs.calls, execCall{cmd, string(stdin)})
		f.execs.mu.Unlock()
		// Only the health check (curl to /dev/null), not the template's download.
		if slices.Contains(cmd, "curl") && slices.Contains(cmd, "/dev/null") && f.failHealth.Load() {
			return arilxc.ExecOutput{Stderr: []byte("curl: (7) Failed to connect"), ExitCode: 7}, nil
		}
		return arilxc.ExecOutput{}, nil
	})
	f.containers = containers.New(containers.Options{
		Backend: f.mock, Storage: f.storage, Jobs: runner, Store: containers.NewStore(conn),
		Bridge: "arilbox0", DefaultStorage: "local-zfs", DefaultTpl: arilxc.Template{Distro: "debian", Release: "13"},
		RootfsPath:   func(n core.ContainerName) string { return "/var/lib/lxc/" + n.String() + "/rootfs" },
		GPUAvailable: func(context.Context) bool { return f.gpu.Load() },
	})
	key := make([]byte, 32)
	sealer, _ := secrets.NewSealer(key)
	f.apps = NewApps(Options{
		Catalog: func() *Catalog { return f.catalog.Load() }, Containers: f.containers, Backend: f.mock,
		Storage: f.storage, Jobs: runner, Store: f.store, Sealer: sealer,
		GPUAvailable: func(context.Context) bool { return f.gpu.Load() },
		Capacity: func(context.Context, string) (uint64, uint64, error) {
			return 4 << 30, 100 << 30, nil
		},
	})
	return f
}

func (f *appsFixture) wait(t *testing.T, id string, err error) jobs.Job {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		j, err := f.runner.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status.Finished() {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return jobs.Job{}
}

func cn(t *testing.T, s string) core.ContainerName {
	t.Helper()
	n, err := core.ParseContainerName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *appsFixture) install(t *testing.T, name string, settings map[string]any) jobs.Job {
	t.Helper()
	id, err := f.apps.Install(context.Background(), InstallRequest{AppID: "web", Name: cn(t, name), Settings: settings})
	return f.wait(t, id, err)
}

func TestInstall(t *testing.T) {
	f := newAppsFixture(t)
	ctx := context.Background()
	j := f.install(t, "site", map[string]any{"GREETING": "salaam", "API_KEY": "key-123-secret"})
	if j.Status != jobs.StatusSucceeded || j.Kind != KindInstall {
		t.Fatalf("job = %s %s %s", j.Status, j.ErrorCode, j.Error)
	}
	var ids []string
	for _, st := range j.Steps {
		ids = append(ids, st.ID)
	}
	want := []string{"ensure_template", "create_dataset", "create_volumes", "create_rootfs", "record",
		"start", "write_units", "pull", "start_app", "health", "record_app"}
	if !slices.Equal(ids, want) {
		t.Errorf("steps = %v", ids)
	}

	// The container is a nested clone of the app-runner template, with the
	// volume at /var/lib/arilbox-app/data and no GPU (none available).
	if got := f.storage.ClonedFrom("site"); got != AppRunnerName {
		t.Errorf("cloned from %q", got)
	}
	spec, _ := f.mock.CreatedSpec(cn(t, "site"))
	if !spec.Nesting || spec.GPU || len(spec.Mounts) != 1 || spec.Mounts[0].Path.String() != "/var/lib/arilbox-app/data" ||
		spec.Limits.MemoryMB != 256 || spec.Limits.DiskGB != 2 {
		t.Errorf("container spec = %+v", spec)
	}

	// Env file: created 0600, then written from stdin (never on the command line).
	if len(f.execs.find("install -m 0600 /dev/null /etc/arilbox-app/web.env")) != 1 {
		t.Error("env file not created 0600")
	}
	dd := f.execs.find("dd of=/etc/arilbox-app/web.env")
	if len(dd) != 1 || !strings.Contains(dd[0].stdin, "API_KEY=key-123-secret\n") || !strings.Contains(dd[0].stdin, "GREETING=salaam\n") {
		t.Errorf("env file write = %+v", dd)
	}
	for _, c := range f.execs.calls {
		if strings.Contains(strings.Join(c.cmd, " "), "key-123-secret") {
			t.Errorf("secret on a command line: %v", c.cmd)
		}
	}
	if len(f.execs.find("podman pull --quiet docker.io/library/busybox@"+digestV1)) != 1 ||
		len(f.execs.find("systemctl start app-web.service")) != 1 || len(f.execs.find("curl -fsS")) == 0 {
		t.Errorf("missing pull/start/health calls: %v", f.execs.calls)
	}

	a, err := f.apps.Get(ctx, cn(t, "site"))
	if err != nil {
		t.Fatal(err)
	}
	if a.Version != "1.0.0" || a.Health != HealthHealthy || !strings.HasPrefix(a.URL, "http://10.88.0.") || !strings.HasSuffix(a.URL, ":8080/") ||
		a.Settings["GREETING"] != "salaam" || a.UpdateAvailable {
		t.Errorf("app = %+v", a)
	}
	if _, ok := a.Settings["API_KEY"]; ok {
		t.Error("secret setting returned")
	}
	r, _ := f.store.get(ctx, "site")
	if !strings.HasPrefix(r.Settings["API_KEY"], "sealed:v1:") || strings.Contains(r.Settings["API_KEY"], "key-123") {
		t.Errorf("secret stored as %q", r.Settings["API_KEY"])
	}
	if c, _ := f.containers.Get(ctx, cn(t, "site")); c.AppID != "web" || c.Template != AppRunnerName {
		t.Errorf("container app_id %q template %q", c.AppID, c.Template)
	}

	// A second install reuses the template.
	before := len(f.storage.Ops())
	if j := f.install(t, "site2", nil); j.Status != jobs.StatusSucceeded {
		t.Fatalf("second install: %s %s", j.Status, j.Error)
	}
	for _, op := range f.storage.Ops()[before:] {
		if strings.Contains(op, "template") {
			t.Errorf("template rebuilt: %s", op)
		}
	}
	list, err := f.apps.List(ctx)
	if err != nil || len(list) != 2 {
		t.Errorf("List = %v, %v", list, err)
	}
}

func TestInstallValidation(t *testing.T) {
	f := newAppsFixture(t)
	ctx := context.Background()
	tests := []struct {
		name string
		req  InstallRequest
		want error
	}{
		{"unknown app", InstallRequest{AppID: "nope", Name: cn(t, "a")}, ErrAppNotFound},
		{"no name", InstallRequest{AppID: "web"}, containers.ErrInvalidRequest},
		{"bad setting", InstallRequest{AppID: "web", Name: cn(t, "a"), Settings: map[string]any{"GREETING": 5.0}}, ErrInvalidSettings},
		{"unknown setting", InstallRequest{AppID: "web", Name: cn(t, "a"), Settings: map[string]any{"X": "y"}}, ErrInvalidSettings},
		{"gpu required", InstallRequest{AppID: "gpu-only", Name: cn(t, "a")}, containers.ErrGPUUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.apps.Install(ctx, tt.req); !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
	f.apps.o.Capacity = func(context.Context, string) (uint64, uint64, error) { return 128 << 20, 100 << 30, nil }
	if _, err := f.apps.Install(ctx, InstallRequest{AppID: "web", Name: cn(t, "a")}); !errors.Is(err, ErrInsufficient) {
		t.Errorf("too little memory: %v", err)
	}
	f.apps.o.Capacity = nil
	f.install(t, "taken", nil)
	if _, err := f.apps.Install(ctx, InstallRequest{AppID: "web", Name: cn(t, "taken")}); !errors.Is(err, arilxc.ErrExists) {
		t.Errorf("name taken: %v", err)
	}

	// With a GPU, gpu-optional apps get it.
	f.gpu.Store(true)
	f.install(t, "gpu-web", nil)
	if spec, _ := f.mock.CreatedSpec(cn(t, "gpu-web")); !spec.GPU {
		t.Error("gpu-optional app did not get the GPU")
	}
	if len(f.execs.find("dd of=/etc/containers/systemd/app-web.container")) == 0 ||
		!strings.Contains(f.execs.find("dd of=/etc/containers/systemd/app-web.container")[1].stdin, "AddDevice=nvidia.com/gpu=all") {
		t.Error("GPU not added to the unit")
	}
}

func TestInstallFailureRemovesEverything(t *testing.T) {
	f := newAppsFixture(t)
	ctx := context.Background()
	f.failHealth.Store(true)
	j := f.install(t, "site", nil)
	if j.Status != jobs.StatusFailed || j.ErrorCode != "app_unhealthy" || j.ErrorStep != "health" {
		t.Fatalf("job = %s %s %s", j.Status, j.ErrorCode, j.ErrorStep)
	}
	if _, err := f.mock.Info(ctx, cn(t, "site")); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("container left: %v", err)
	}
	if f.storage.Has("site") || len(f.storage.VolumeNames("site")) != 0 {
		t.Error("datasets left")
	}
	if _, err := f.store.get(ctx, "site"); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("app record: %v", err)
	}
	if f.storage.Templates()[AppRunnerName] != "sealed" {
		t.Error("the shared template was removed")
	}
}

func TestUpdateAndAutomaticRollback(t *testing.T) {
	f := newAppsFixture(t)
	ctx := context.Background()
	f.install(t, "site", map[string]any{"GREETING": "salaam"})
	if _, err := f.apps.Update(ctx, cn(t, "site")); !errors.Is(err, ErrUpToDate) {
		t.Errorf("up to date: %v", err)
	}

	// 1.1.0 is healthy: updated, settings kept, snapshot kept.
	f.catalog.Store(catalogOf(t, webManifest("1.1.0", digestV2)))
	if a, _ := f.apps.Get(ctx, cn(t, "site")); !a.UpdateAvailable || a.AvailableVersion != "1.1.0" {
		t.Errorf("update not offered: %+v", a)
	}
	id, err := f.apps.Update(ctx, cn(t, "site"))
	j := f.wait(t, id, err)
	if j.Status != jobs.StatusSucceeded || j.Kind != KindUpdate {
		t.Fatalf("update: %s %s %s", j.Status, j.ErrorCode, j.Error)
	}
	a, _ := f.apps.Get(ctx, cn(t, "site"))
	if a.Version != "1.1.0" || a.Settings["GREETING"] != "salaam" || a.UpdateAvailable {
		t.Errorf("after update: %+v", a)
	}
	if len(f.execs.find("podman pull --quiet docker.io/library/busybox@"+digestV2)) != 1 || len(f.execs.find("systemctl restart app-web.service")) != 1 {
		t.Error("new image not pulled or service not restarted")
	}
	snaps, _ := f.storage.Snapshots(ctx, "local-zfs", cn(t, "site"))
	if len(snaps) != 1 || !strings.HasPrefix(snaps[0].Name, "arilbox-update-") {
		t.Errorf("snapshots = %+v", snaps)
	}

	// 1.2.0 never becomes healthy: the snapshot is restored automatically.
	f.catalog.Store(catalogOf(t, webManifest("1.2.0", digestV1)))
	f.failHealth.Store(true)
	f.apps.o.Now = func() time.Time { return time.Now().UTC().Add(time.Hour) } // a distinct snapshot name
	id, err = f.apps.Update(ctx, cn(t, "site"))
	j = f.wait(t, id, err)
	if j.Status != jobs.StatusFailed || j.ErrorCode != "app_unhealthy" {
		t.Fatalf("failed update: %s %s", j.Status, j.ErrorCode)
	}
	var rolledBack bool
	for _, op := range f.storage.Ops() {
		if strings.HasPrefix(op, "rollback:site@arilbox-update-") && strings.HasSuffix(op, "discard=false") {
			rolledBack = true
		}
	}
	if !rolledBack {
		t.Errorf("no rollback: %v", f.storage.Ops())
	}
	if info, _ := f.mock.Info(ctx, cn(t, "site")); info.State != arilxc.StateRunning {
		t.Errorf("state after rollback = %s", info.State)
	}
	f.failHealth.Store(false)
	if a, _ := f.apps.Get(ctx, cn(t, "site")); a.Version != "1.1.0" || !a.UpdateAvailable {
		t.Errorf("after rollback: %+v", a)
	}
}

func TestUninstall(t *testing.T) {
	f := newAppsFixture(t)
	ctx := context.Background()
	f.install(t, "keep", nil)
	f.install(t, "drop", nil)

	id, err := f.apps.Uninstall(ctx, cn(t, "keep"), true)
	if j := f.wait(t, id, err); j.Status != jobs.StatusSucceeded || j.Kind != KindUninstall {
		t.Fatalf("uninstall: %s %s", j.Status, j.Error)
	}
	if f.storage.Has("keep") || !slices.Equal(f.storage.VolumeNames("keep"), []string{"data"}) {
		t.Errorf("keep_data: rootfs %v volumes %v", f.storage.Has("keep"), f.storage.VolumeNames("keep"))
	}
	id, err = f.apps.Uninstall(ctx, cn(t, "drop"), false)
	f.wait(t, id, err)
	if len(f.storage.VolumeNames("drop")) != 0 {
		t.Error("volumes kept without keep_data")
	}
	if list, _ := f.apps.List(ctx); len(list) != 0 {
		t.Errorf("apps left: %+v", list)
	}
	if _, err := f.apps.Uninstall(ctx, cn(t, "drop"), false); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("uninstall twice: %v", err)
	}

	// Reinstalling with the same name adopts the kept volume.
	f.install(t, "keep", nil)
	var adopted bool
	for _, op := range f.storage.Ops() {
		adopted = adopted || op == "adopt-volume:keep/data"
	}
	if !adopted {
		t.Error("kept volume not adopted on reinstall")
	}
}
