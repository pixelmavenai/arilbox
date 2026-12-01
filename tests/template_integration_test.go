//go:build lxc_integration

package tests

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/catalog"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/testutil"
)

// testName returns a fresh integration-test name, removed completely at
// cleanup (cleanups run last-registered first).
func testName(t *testing.T) core.ContainerName {
	t.Helper()
	raw := testutil.TestName(t)
	n, err := core.ParseContainerName(raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testutil.DestroyEverything(raw); err != nil {
			t.Errorf("cleanup %s: %v", raw, err)
		}
	})
	return n
}

// TestAppRunnerTemplate builds the real app-runner template (SPEC §5.5) and
// clones two containers from it: each gets its own hostname, machine-id and
// address, Podman works, and with a GPU the CDI unit makes it usable in
// Podman containers.
func TestAppRunnerTemplate(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	tpl := testName(t) // registered first: destroyed after its clones
	spec := containers.TemplateSpec{
		Name: tpl, From: arilxc.Template{Distro: "debian", Release: "13"},
		Builder: testName(t), Pool: testPool, Steps: catalog.AppRunnerSteps(),
	}
	id, err := e.svc.BuildTemplate(ctx, spec)
	e.mustSucceed(t, "build template", id, err, 30*time.Minute)
	if _, err := e.backend.Info(ctx, spec.Builder); err == nil {
		t.Error("builder container still exists")
	}
	base, ok, err := e.svc.TemplateReady(ctx, spec)
	if err != nil || !ok {
		t.Fatalf("TemplateReady = %v, %v", ok, err)
	}
	t.Logf("template distro config: %+v", base.Distro)

	gpu := false
	if c, err := hostinfo.NewReader().Capabilities(ctx); err == nil && c.NVIDIA {
		gpu = true
	}
	var names []core.ContainerName
	ids := map[string]string{}
	ips := map[string]string{}
	for range 2 {
		name := testName(t)
		names = append(names, name)
		started := time.Now()
		steps, err := e.svc.CreateSteps(ctx, containers.CreateRequest{Name: name, Base: &base, Nesting: true, GPU: gpu})
		if err != nil {
			t.Fatal(err)
		}
		id, err := e.runner.Submit(ctx, jobs.Spec{Kind: containers.KindCreate, Target: name.String(), Steps: steps})
		e.mustSucceed(t, "create from template", id, err, 5*time.Minute)
		t.Logf("created %s from the template in %s", name, time.Since(started).Round(time.Millisecond))
		id, err = e.svc.Start(ctx, name)
		e.mustSucceed(t, "start", id, err, 3*time.Minute)

		if got := strings.TrimSpace(execOK(t, e.backend, name, "hostname")); got != name.String() {
			t.Errorf("hostname = %q, want %q", got, name)
		}
		mid := strings.TrimSpace(execOK(t, e.backend, name, "cat", "/etc/machine-id"))
		if len(mid) != 32 {
			t.Errorf("machine-id of %s = %q", name, mid)
		}
		ids[mid] = name.String()
		info, err := e.backend.Info(ctx, name)
		if err != nil || len(info.IPv4) == 0 {
			t.Fatalf("info of %s = %+v, %v", name, info, err)
		}
		ips[info.IPv4[0]] = name.String()
		execOK(t, e.backend, name, "podman", "--version")
	}
	if len(ids) != 2 || len(ips) != 2 {
		t.Errorf("clones share identity: machine-ids %v, addresses %v", ids, ips)
	}

	if gpu {
		name := names[0]
		// The CDI unit runs at boot; give it a moment.
		var state string
		for range 30 {
			out, _ := e.backend.Exec(ctx, name, []string{"systemctl", "is-active", catalog.CDIUnitName}, nil)
			if state = strings.TrimSpace(string(out.Stdout)); state == "active" {
				break
			}
			time.Sleep(time.Second)
		}
		if state != "active" {
			t.Fatalf("%s is %q", catalog.CDIUnitName, state)
		}
		out := execTimeout(t, e, name, 10*time.Minute, nil, "podman", "run", "--rm", "--device", "nvidia.com/gpu=all", debianImage, "nvidia-smi", "-L")
		if !strings.Contains(out, "GPU 0") {
			t.Errorf("nvidia-smi -L in podman = %q", out)
		}
	}

	for _, name := range names {
		id, err := e.svc.Delete(ctx, name, true, false)
		e.mustSucceed(t, "delete", id, err, 3*time.Minute)
	}
}
