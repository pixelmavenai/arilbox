package containers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/jobs"
)

func TestCreateWithGPUAndNesting(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.o.GPUAvailable = func(context.Context) bool { return true }

	f.done(t)(f.svc.Create(ctx, CreateRequest{Name: cn(t, "ai"), GPU: true, GPUs: []int{1, 0}, Nesting: true}))
	spec, ok := f.mock.CreatedSpec(cn(t, "ai"))
	if !ok || !spec.GPU || !spec.Nesting || !slices.Equal(spec.GPUs, []int{1, 0}) {
		t.Errorf("backend spec = %+v", spec)
	}
	c, err := f.svc.Get(ctx, cn(t, "ai"))
	if err != nil || !c.GPU || !c.Nesting || !slices.Equal(c.GPUs, []int{1, 0}) {
		t.Errorf("container = %+v, %v", c, err)
	}

	// All GPUs: stored as an empty list, not null.
	f.done(t)(f.svc.Create(ctx, CreateRequest{Name: cn(t, "all"), GPU: true}))
	if c, _ := f.svc.Get(ctx, cn(t, "all")); c.GPUs == nil || len(c.GPUs) != 0 {
		t.Errorf("GPUs = %#v, want empty", c.GPUs)
	}

	f.svc.o.GPUAvailable = func(context.Context) bool { return false }
	if _, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, "later"), GPU: true}); !errors.Is(err, ErrGPUUnavailable) {
		t.Errorf("GPU without NVIDIA: %v", err)
	}
}

func testTemplate(t *testing.T) TemplateSpec {
	return TemplateSpec{
		Name:    cn(t, "app-runner-debian13-v1"),
		From:    arilxc.Template{Distro: "debian", Release: "13"},
		Builder: cn(t, BuilderPrefix+"app-runner"),
		Steps: []ProvisionStep{
			{Label: "Install", Cmd: []string{"apt-get", "install", "-y", "podman"}},
			{Label: "Write", Cmd: []string{"tee", "/etc/x"}, Stdin: []byte("hello\n"), Timeout: time.Minute},
		},
	}
}

type execCall struct {
	cmd   []string
	stdin string
}

func recordExec(f *fixture, failOn string) *[]execCall {
	var calls []execCall
	var mu sync.Mutex
	f.mock.SetExec(func(_ core.ContainerName, cmd []string, stdin []byte) (arilxc.ExecOutput, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, execCall{cmd, string(stdin)})
		if failOn != "" && slices.Contains(cmd, failOn) {
			return arilxc.ExecOutput{Stderr: []byte("E: something broke\n"), ExitCode: 100}, nil
		}
		return arilxc.ExecOutput{}, nil
	})
	return &calls
}

func TestBuildTemplate(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	spec := testTemplate(t)
	calls := recordExec(f, "")

	j := f.done(t)(f.svc.BuildTemplate(ctx, spec))
	if j.Kind != KindTemplateBuild || j.Target != "template/app-runner-debian13-v1" {
		t.Errorf("job = %s %s", j.Kind, j.Target)
	}
	if got := f.storage.Templates(); got["app-runner-debian13-v1"] != "sealed" {
		t.Errorf("templates = %v", got)
	}
	if _, err := f.mock.Info(ctx, spec.Builder); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("builder still exists: %v", err)
	}
	want := []execCall{
		{[]string{"timeout", "--kill-after=10", "600s", "apt-get", "install", "-y", "podman"}, ""},
		{[]string{"timeout", "--kill-after=10", "60s", "tee", "/etc/x"}, "hello\n"},
	}
	if diff := cmp.Diff(want, *calls, cmp.AllowUnexported(execCall{})); diff != "" {
		t.Errorf("exec calls (-want +got):\n%s", diff)
	}
	base, ok, err := f.svc.TemplateReady(ctx, spec)
	if err != nil || !ok || base.Version.String() != "sealed" || !slices.Equal(base.Distro.Includes, arilxc.MockDistroConfig().Includes) {
		t.Fatalf("TemplateReady = %+v, %v, %v", base, ok, err)
	}

	// Ready: a second build does nothing.
	n := len(f.storage.Ops())
	f.done(t)(f.svc.BuildTemplate(ctx, spec))
	if len(f.storage.Ops()) != n {
		t.Errorf("rebuilt a ready template: %v", f.storage.Ops()[n:])
	}
}

func TestBuildTemplateFailureCleansUp(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	spec := testTemplate(t)
	recordExec(f, "podman")

	id, err := f.svc.BuildTemplate(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(t, id)
	if j.Status != jobs.StatusFailed || j.ErrorCode != "template_build_failed" {
		t.Fatalf("job = %s %s %s", j.Status, j.ErrorCode, j.Error)
	}
	if got := f.storage.Templates(); len(got) != 0 {
		t.Errorf("templates left: %v", got)
	}
	if _, err := f.mock.Info(ctx, spec.Builder); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("builder left: %v", err)
	}
	if _, found, _ := f.store.getTemplate(ctx, spec.Name.String()); found {
		t.Error("template record left")
	}
	if !jobLogContains(t, f, id, "E: something broke") {
		t.Error("command output not in the job log")
	}
}

func jobLogContains(t *testing.T, f *fixture, id, text string) bool {
	t.Helper()
	j, err := f.runner.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range j.Steps {
		for _, l := range st.Log {
			if strings.Contains(l, text) {
				return true
			}
		}
	}
	return false
}

func TestBuildTemplateLeftovers(t *testing.T) {
	ctx := context.Background()
	spec := testTemplate(t)

	t.Run("interrupted build is ours", func(t *testing.T) {
		f := newFixture(t)
		recordExec(f, "")
		if err := f.mock.Create(ctx, arilxc.CreateSpec{Name: spec.Builder}); err != nil {
			t.Fatal(err)
		}
		_ = f.storage.CreateTemplateFS(ctx, "local-zfs", spec.Name, "/x")
		_ = f.store.putTemplate(ctx, templateRecord{Name: spec.Name.String(), Pool: "local-zfs", Version: "sealed",
			State: templateBuilding, Builder: spec.Builder.String()}, time.Now())
		f.done(t)(f.svc.BuildTemplate(ctx, spec))
		if _, ok, _ := f.svc.TemplateReady(ctx, spec); !ok {
			t.Error("template not ready after rebuilding")
		}
	})

	t.Run("foreign container with the builder's name", func(t *testing.T) {
		f := newFixture(t)
		recordExec(f, "")
		if err := f.mock.Create(ctx, arilxc.CreateSpec{Name: spec.Builder}); err != nil {
			t.Fatal(err)
		}
		id, err := f.svc.BuildTemplate(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if j := f.wait(t, id); j.Status != jobs.StatusFailed {
			t.Fatalf("job = %s", j.Status)
		}
		if _, err := f.mock.Info(ctx, spec.Builder); err != nil {
			t.Errorf("foreign container was removed: %v", err)
		}
	})
}

func TestCreateFromTemplate(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	spec := testTemplate(t)
	recordExec(f, "")
	var base Base
	jobID, err := f.runner.Submit(ctx, jobs.Spec{Kind: "test", Target: "x", Steps: []jobs.Step{f.svc.EnsureTemplateStep(spec, &base)}})
	f.done(t)(jobID, err)

	if _, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, "app"), Base: &base}); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("public Create with Base: %v", err)
	}
	if _, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, BuilderPrefix+"x")}); !errors.Is(err, core.ErrInvalidName) {
		t.Errorf("reserved builder prefix: %v", err)
	}

	steps, err := f.svc.CreateSteps(ctx, CreateRequest{Name: cn(t, "app"), Base: &base, Nesting: true})
	if err != nil {
		t.Fatal(err)
	}
	f.done(t)(f.runner.Submit(ctx, jobs.Spec{Kind: KindCreate, Target: "app", Steps: steps}))
	if got := f.storage.ClonedFrom("app"); got != spec.Name.String() {
		t.Errorf("cloned from %q", got)
	}
	cs, _ := f.mock.CreatedSpec(cn(t, "app"))
	if cs.Prepared == nil || cs.Prepared.Arch != "linux64" {
		t.Errorf("backend spec = %+v", cs)
	}
	if c, _ := f.svc.Get(ctx, cn(t, "app")); c.Template != "app-runner-debian13-v1" {
		t.Errorf("template = %q", c.Template)
	}
	// The template cannot go while a clone exists.
	if err := f.storage.DestroyTemplate(ctx, "local-zfs", spec.Name); err == nil {
		t.Error("template with a clone destroyed")
	}
}
