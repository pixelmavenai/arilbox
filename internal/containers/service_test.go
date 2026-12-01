package containers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/storage"
	"github.com/pixelmavenai/arilbox/internal/storage/storagetest"
)

type fixture struct {
	svc     *Service
	mock    *arilxc.Mock
	storage *storagetest.Fake
	runner  *jobs.Runner
	store   *Store
}

func newFixture(t *testing.T) *fixture {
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

	f := &fixture{mock: arilxc.NewMock(), storage: storagetest.New(), runner: runner, store: NewStore(conn)}
	f.svc = New(Options{
		Backend:        f.mock,
		Storage:        f.storage,
		Jobs:           runner,
		Store:          f.store,
		Bridge:         "arilbox0",
		DefaultStorage: "local-zfs",
		DefaultTpl:     arilxc.Template{Distro: "debian", Release: "13"},
		RootfsPath:     func(n core.ContainerName) string { return "/var/lib/lxc/" + n.String() + "/rootfs" },
	})
	return f
}

func vn(t *testing.T, s string) core.VolumeName {
	t.Helper()
	v, err := core.ParseVolumeName(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func mp(t *testing.T, s string) core.MountPath {
	t.Helper()
	p, err := core.ParseMountPath(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func cn(t *testing.T, s string) core.ContainerName {
	t.Helper()
	n, err := core.ParseContainerName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) wait(t *testing.T, id string) jobs.Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.runner.Follow(ctx, id, 0, func(jobs.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j, err := f.runner.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (f *fixture) create(t *testing.T, name string) {
	t.Helper()
	id, err := f.svc.Create(context.Background(), CreateRequest{Name: cn(t, name)})
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(t, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("create job %s: %s %s", j.Status, j.ErrorCode, j.Error)
	}
}

func TestCreateHappyPath(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id, err := f.svc.Create(ctx, CreateRequest{
		Name: cn(t, "web"), Limits: arilxc.Limits{Cores: 2, MemoryMB: 1024}, Autostart: true, Description: "test box",
	})
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(t, id)
	if j.Status != jobs.StatusSucceeded || j.Kind != KindCreate || j.Target != "web" {
		t.Fatalf("job = %+v", j)
	}
	var stepIDs []string
	for _, s := range j.Steps {
		stepIDs = append(stepIDs, s.ID)
	}
	if !slices.Equal(stepIDs, []string{"create_dataset", "create_volumes", "create_rootfs", "record"}) {
		t.Errorf("steps = %v", stepIDs)
	}
	if !f.storage.Has("web") {
		t.Error("dataset not created")
	}
	if f.storage.Ops()[0] != "create:web@/var/lib/lxc/web/rootfs" {
		t.Errorf("storage op = %s", f.storage.Ops()[0])
	}
	c, err := f.svc.Get(ctx, cn(t, "web"))
	if err != nil {
		t.Fatal(err)
	}
	if c.State != arilxc.StateStopped || c.Template != "debian/13" || c.Storage != "local-zfs" ||
		c.Limits.Cores != 2 || !c.Autostart || c.Description != "test box" || c.CreatedAt.IsZero() {
		t.Errorf("container = %+v", c)
	}
	if l, _ := f.mock.Limits(cn(t, "web")); l.MemoryMB != 1024 {
		t.Errorf("backend limits = %+v", l)
	}
}

func TestCreateCompensation(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(f *fixture)
		wantStep string
		wantCode string
	}{
		{"dataset fails", func(f *fixture) { f.storage.FailCreate = errors.New("zfs down") }, "create_dataset", jobs.CodeStepFailed},
		{"rootfs fails", func(f *fixture) { f.mock.FailOn(arilxc.OpCreate, arilxc.ErrTemplateDownload) }, "create_rootfs", "template_download_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.setup(f)
			id, err := f.svc.Create(context.Background(), CreateRequest{Name: cn(t, "web")})
			if err != nil {
				t.Fatal(err)
			}
			j := f.wait(t, id)
			if j.Status != jobs.StatusFailed || j.ErrorStep != tt.wantStep || j.ErrorCode != tt.wantCode {
				t.Fatalf("job status=%s step=%s code=%s", j.Status, j.ErrorStep, j.ErrorCode)
			}
			if f.storage.Has("web") {
				t.Error("dataset left behind")
			}
			if _, err := f.mock.Info(context.Background(), cn(t, "web")); !errors.Is(err, arilxc.ErrNotFound) {
				t.Error("container left behind")
			}
			if list, _ := f.svc.List(context.Background()); len(list) != 0 {
				t.Errorf("record left behind: %+v", list)
			}
		})
	}
}

// racingBackend inserts a conflicting record while the container is being
// created, so the record step fails after the container exists.
type racingBackend struct {
	*arilxc.Mock
	store *Store
}

func (r racingBackend) Create(ctx context.Context, spec arilxc.CreateSpec) error {
	if err := r.Mock.Create(ctx, spec); err != nil {
		return err
	}
	return r.store.Insert(ctx, Record{Name: spec.Name.String(), Storage: "local-zfs", CreatedAt: time.Now()})
}

func TestCreateRecordFailureRollsBackContainerAndDataset(t *testing.T) {
	f := newFixture(t)
	f.svc.o.Backend = racingBackend{Mock: f.mock, store: f.store}
	id, err := f.svc.Create(context.Background(), CreateRequest{Name: cn(t, "race")})
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(t, id)
	if j.Status != jobs.StatusFailed || j.ErrorStep != "record" {
		t.Fatalf("job status=%s step=%s", j.Status, j.ErrorStep)
	}
	for _, s := range j.Steps[:2] {
		if s.Status != jobs.StepCompensated {
			t.Errorf("step %s = %s, want compensated", s.ID, s.Status)
		}
	}
	if f.storage.Has("race") {
		t.Error("dataset left behind")
	}
	if _, err := f.mock.Info(context.Background(), cn(t, "race")); !errors.Is(err, arilxc.ErrNotFound) {
		t.Error("container left behind")
	}
	// Destroy order: dataset first, then LXC (never delete a mounted fs).
	ops := f.storage.Ops()
	if !slices.Contains(ops, "destroy:race") {
		t.Errorf("storage ops = %v", ops)
	}
}

func TestCreateValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := f.mock.Create(ctx, arilxc.CreateSpec{Name: cn(t, "unmanaged")}); err != nil {
		t.Fatal(err)
	}
	f.storage.AddDataset("leftover")
	f.create(t, "taken")

	tests := []struct {
		name    string
		req     CreateRequest
		wantErr error
	}{
		{"zero name", CreateRequest{}, ErrInvalidRequest},
		{"gpu without nvidia", CreateRequest{Name: cn(t, "a"), GPU: true}, ErrGPUUnavailable},
		{"gpus without gpu", CreateRequest{Name: cn(t, "a"), GPUs: []int{0}}, ErrInvalidRequest},
		{"bad gpu index", CreateRequest{Name: cn(t, "a"), GPU: true, GPUs: []int{99}}, ErrInvalidRequest},
		{"too many volumes", CreateRequest{Name: cn(t, "a"), Volumes: make([]VolumeRequest, MaxVolumes+1)}, ErrInvalidRequest},
		{"volume without path", CreateRequest{Name: cn(t, "a"), Volumes: []VolumeRequest{{Name: vn(t, "data")}}}, ErrInvalidRequest},
		{"duplicate volume", CreateRequest{Name: cn(t, "a"), Volumes: []VolumeRequest{
			{Name: vn(t, "data"), Path: mp(t, "/a")}, {Name: vn(t, "data"), Path: mp(t, "/b")}}}, ErrInvalidRequest},
		{"nested mounts", CreateRequest{Name: cn(t, "a"), Volumes: []VolumeRequest{
			{Name: vn(t, "a"), Path: mp(t, "/srv")}, {Name: vn(t, "b"), Path: mp(t, "/srv/x")}}}, ErrInvalidRequest},
		{"huge volume", CreateRequest{Name: cn(t, "a"), Volumes: []VolumeRequest{
			{Name: vn(t, "a"), Path: mp(t, "/srv"), SizeGB: arilxc.MaxDiskGB + 1}}}, arilxc.ErrInvalidLimits},
		{"bad template", CreateRequest{Name: cn(t, "a"), Distro: "debian", Release: "12"}, arilxc.ErrInvalidTemplate},
		{"half template", CreateRequest{Name: cn(t, "a"), Distro: "debian"}, arilxc.ErrInvalidTemplate},
		{"unknown pool", CreateRequest{Name: cn(t, "a"), Storage: "nope"}, storage.ErrPoolNotFound},
		{"dir pool", CreateRequest{Name: cn(t, "a"), Storage: "local-dir"}, storage.ErrNotImplemented},
		{"unavailable pool", CreateRequest{Name: cn(t, "a"), Storage: "offline"}, storage.ErrPoolUnavailable},
		{"bad limits", CreateRequest{Name: cn(t, "a"), Limits: arilxc.Limits{MemoryMB: 1}}, arilxc.ErrInvalidLimits},
		{"other bridge", CreateRequest{Name: cn(t, "a"), Bridge: "vmbr0"}, ErrInvalidRequest},
		{"static mode", CreateRequest{Name: cn(t, "a"), NetworkMode: "static"}, ErrInvalidRequest},
		{"managed exists", CreateRequest{Name: cn(t, "taken")}, arilxc.ErrExists},
		{"unmanaged lxc exists", CreateRequest{Name: cn(t, "unmanaged")}, arilxc.ErrExists},
		{"dataset exists", CreateRequest{Name: cn(t, "leftover")}, arilxc.ErrExists},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := f.svc.Create(ctx, tt.req)
			if !errors.Is(err, tt.wantErr) || id != "" {
				t.Fatalf("Create = %q, %v; want %v", id, err, tt.wantErr)
			}
		})
	}
}

func TestListOnlyManagedAndMissingIsError(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := f.mock.Create(ctx, arilxc.CreateSpec{Name: cn(t, "devs-own")}); err != nil {
		t.Fatal(err)
	}
	f.create(t, "web")
	if err := f.store.Insert(ctx, Record{Name: "ghost", Storage: "local-zfs", Template: "debian/13", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range list {
		names = append(names, c.Name+":"+string(c.State))
	}
	if !slices.Equal(names, []string{"ghost:error", "web:stopped"}) {
		t.Errorf("List = %v", names)
	}
	if _, err := f.svc.Get(ctx, cn(t, "devs-own")); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("Get unmanaged error = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Start(ctx, cn(t, "devs-own")); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("Start unmanaged error = %v, want ErrNotFound", err)
	}
}

func TestLifecycle(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	name := cn(t, "web")
	f.create(t, "web")

	if _, err := f.svc.Stop(ctx, name, 0); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Stop stopped = %v, want ErrWrongState", err)
	}
	if _, err := f.svc.Restart(ctx, name); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Restart stopped = %v, want ErrWrongState", err)
	}

	id, err := f.svc.Start(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(t, id)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("start job = %s", j.Status)
	}
	if log := j.Steps[0].Log; len(log) == 0 || log[len(log)-1] == "" {
		t.Errorf("start log = %q", log)
	}
	if _, err := f.svc.Start(ctx, name); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Start running = %v, want ErrWrongState", err)
	}
	if _, err := f.svc.Delete(ctx, name, false, false); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Delete running without force = %v, want ErrWrongState", err)
	}

	id, err = f.svc.Restart(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(t, id); j.Status != jobs.StatusSucceeded || len(j.Steps) != 2 {
		t.Fatalf("restart job = %s with %d steps", j.Status, len(j.Steps))
	}

	if _, err := f.svc.Stop(ctx, name, MaxStopTimeout+time.Second); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("Stop with huge timeout = %v, want ErrInvalidRequest", err)
	}
	id, err = f.svc.Stop(ctx, name, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(t, id); j.Status != jobs.StatusSucceeded {
		t.Fatalf("stop job = %s", j.Status)
	}

	id, err = f.svc.Delete(ctx, name, false, false)
	if err != nil {
		t.Fatal(err)
	}
	j = f.wait(t, id)
	if j.Status != jobs.StatusSucceeded || len(j.Steps) != 3 {
		t.Fatalf("delete job = %s with %d steps", j.Status, len(j.Steps))
	}
	if f.storage.Has("web") {
		t.Error("dataset left after delete")
	}
	if _, err := f.svc.Get(ctx, name); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("Get after delete = %v", err)
	}
	if _, err := f.mock.Info(ctx, name); !errors.Is(err, arilxc.ErrNotFound) {
		t.Error("LXC container left after delete")
	}
}

func TestForceDeleteRunning(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	name := cn(t, "web")
	f.create(t, "web")
	if j := f.wait(t, must(t)(f.svc.Start(ctx, name))); j.Status != jobs.StatusSucceeded {
		t.Fatal("start failed")
	}
	j := f.wait(t, must(t)(f.svc.Delete(ctx, name, true, false)))
	if j.Status != jobs.StatusSucceeded || j.Steps[0].ID != "kill" {
		t.Fatalf("force delete = %s, first step %s", j.Status, j.Steps[0].ID)
	}
	if _, err := f.mock.Info(ctx, name); !errors.Is(err, arilxc.ErrNotFound) {
		t.Error("container left after force delete")
	}
}

func TestDeleteGhostRecord(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if err := f.store.Insert(ctx, Record{Name: "ghost", Storage: "local-zfs", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	j := f.wait(t, must(t)(f.svc.Delete(ctx, cn(t, "ghost"), false, false)))
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("delete ghost = %s %s", j.Status, j.Error)
	}
	if list, _ := f.svc.List(ctx); len(list) != 0 {
		t.Error("ghost record not removed")
	}
}

func TestBusyTarget(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	name := cn(t, "web")
	f.create(t, "web")
	block := make(chan struct{})
	_, err := f.runner.Submit(ctx, jobs.Spec{Kind: "test.block", Target: "web", Steps: []jobs.Step{jobs.StepFunc{
		StepID: "block", StepLabel: "Block",
		RunFn: func(ctx context.Context, _ *jobs.Ctx) error { <-block; return nil },
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer close(block)
	if _, err := f.svc.Start(ctx, name); !errors.Is(err, jobs.ErrTargetBusy) {
		t.Errorf("Start while busy = %v, want ErrTargetBusy", err)
	}
	if _, err := f.svc.Create(ctx, CreateRequest{Name: name}); !errors.Is(err, jobs.ErrTargetBusy) {
		t.Errorf("Create while busy = %v, want ErrTargetBusy", err)
	}
}

func must(t *testing.T) func(string, error) string {
	return func(id string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
}

// partialCreateBackend mimics liblxc on a failed create: the definition
// exists, but Create returns an error. Destroy records whether the dataset
// was still there (LXC cannot remove a rootfs that is a mounted dataset).
type partialCreateBackend struct {
	*arilxc.Mock
	storage    *storagetest.Fake
	destroyErr error

	mu                  sync.Mutex
	destroyedWhileMount bool
}

func (p *partialCreateBackend) Create(ctx context.Context, spec arilxc.CreateSpec) error {
	if err := p.Mock.Create(ctx, spec); err != nil {
		return err
	}
	return fmt.Errorf("%w: template script failed", arilxc.ErrTemplateDownload)
}

func (p *partialCreateBackend) Destroy(ctx context.Context, name core.ContainerName) error {
	p.mu.Lock()
	if p.storage.Has(name.String()) {
		p.destroyedWhileMount = true
	}
	p.mu.Unlock()
	if p.destroyErr != nil {
		return p.destroyErr
	}
	return p.Mock.Destroy(ctx, name)
}

func TestCreateFailureWithPartialDefinition(t *testing.T) {
	tests := []struct {
		name       string
		destroyErr error
		wantCode   string
		wantGone   bool
	}{
		{"cleaned up dataset first", nil, "template_download_failed", true},
		{"destroy fails", errors.New("lxc destroy failed"), jobs.CodeRollbackIncomplete, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			b := &partialCreateBackend{Mock: f.mock, storage: f.storage, destroyErr: tt.destroyErr}
			f.svc.o.Backend = b
			id, err := f.svc.Create(context.Background(), CreateRequest{Name: cn(t, "half")})
			if err != nil {
				t.Fatal(err)
			}
			j := f.wait(t, id)
			if j.Status != jobs.StatusFailed || j.ErrorStep != "create_rootfs" || j.ErrorCode != tt.wantCode {
				t.Fatalf("job status=%s step=%s code=%s", j.Status, j.ErrorStep, j.ErrorCode)
			}
			if f.storage.Has("half") {
				t.Error("dataset left behind")
			}
			b.mu.Lock()
			if b.destroyedWhileMount {
				t.Error("LXC Destroy ran while the dataset still existed")
			}
			b.mu.Unlock()
			_, err = f.mock.Info(context.Background(), cn(t, "half"))
			if gone := errors.Is(err, arilxc.ErrNotFound); gone != tt.wantGone {
				t.Errorf("definition gone = %v, want %v", gone, tt.wantGone)
			}
		})
	}
}

func TestConsoleOnlyForManagedRunning(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.svc.Console(ctx, cn(t, "ghost"), arilxc.TermSize{}); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("unmanaged: %v", err)
	}
	f.create(t, "web")
	if _, err := f.svc.Console(ctx, cn(t, "web"), arilxc.TermSize{}); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("stopped: %v", err)
	}
	id, err := f.svc.Start(ctx, cn(t, "web"))
	if err != nil {
		t.Fatal(err)
	}
	f.wait(t, id)
	con, err := f.svc.Console(ctx, cn(t, "web"), arilxc.TermSize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = con.Close() }()
	if got := f.mock.LastConsole().Sizes(); len(got) != 1 || got[0] != (arilxc.TermSize{Cols: 100, Rows: 30}) {
		t.Errorf("console size = %v", got)
	}
	if lines, err := f.svc.Log(ctx, cn(t, "web"), 10); err != nil || lines == nil {
		t.Errorf("Log = %v, %v", lines, err)
	}
	if _, err := f.svc.Log(ctx, cn(t, "ghost"), 10); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("Log unmanaged: %v", err)
	}
}

func TestCreateWithoutAnyPool(t *testing.T) {
	f := newFixture(t)
	f.svc.o.DefaultStorage = ""
	_, err := f.svc.Create(context.Background(), CreateRequest{Name: cn(t, "a")})
	if !errors.Is(err, storage.ErrPoolUnavailable) {
		t.Fatalf("Create = %v, want ErrPoolUnavailable", err)
	}
}
