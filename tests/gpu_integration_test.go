//go:build lxc_integration

package tests

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/testutil"
)

// Images pinned by digest for the nesting probe.
const (
	busyboxImage = "docker.io/library/busybox@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec" // 1.37.0
	debianImage  = "docker.io/library/debian@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0"  // trixie-slim
)

func requireNVIDIA(t *testing.T) {
	t.Helper()
	c, err := hostinfo.NewReader().Capabilities(context.Background())
	if err != nil || !c.NVIDIA {
		t.Skip("no NVIDIA GPU on this host (capabilities.nvidia = false)")
	}
}

// execTimeout runs cmd with coreutils timeout inside the container, since an
// attached process cannot be cancelled from outside.
func execTimeout(t *testing.T, e *env, name core.ContainerName, d time.Duration, stdin []byte, cmd ...string) string {
	t.Helper()
	full := append([]string{"timeout", "--kill-after=10", strconv.Itoa(int(d.Seconds())) + "s"}, cmd...)
	out, err := e.backend.Exec(context.Background(), name, full, stdin)
	if err != nil {
		t.Fatalf("exec %v: %v", cmd, err)
	}
	if out.ExitCode != 0 {
		t.Fatalf("exec %v: exit %d\nstdout: %s\nstderr: %s", cmd, out.ExitCode, tailText(out.Stdout), tailText(out.Stderr))
	}
	return string(out.Stdout)
}

func tailText(b []byte) string {
	if len(b) > 4000 {
		b = b[len(b)-4000:]
	}
	return string(b)
}

func newTestContainer(t *testing.T, e *env, req containers.CreateRequest) core.ContainerName {
	t.Helper()
	raw := testutil.TestName(t)
	name, err := core.ParseContainerName(raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testutil.DestroyEverything(raw); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	req.Name = name
	ctx := context.Background()
	id, err := e.svc.Create(ctx, req)
	e.mustSucceed(t, "create", id, err, 15*time.Minute)
	id, err = e.svc.Start(ctx, name)
	e.mustSucceed(t, "start", id, err, 3*time.Minute)
	return name
}

// TestGPUContainer: the NVIDIA hook gives a working nvidia-smi inside an
// unprivileged container (SPEC §10, M5 acceptance).
func TestGPUContainer(t *testing.T) {
	requireNVIDIA(t)
	e := setup(t)
	name := newTestContainer(t, e, containers.CreateRequest{GPU: true})
	out := execTimeout(t, e, name, time.Minute, nil, "nvidia-smi", "-L")
	if !strings.Contains(out, "GPU 0") {
		t.Errorf("nvidia-smi -L inside = %q", out)
	}
	t.Logf("nvidia-smi -L: %s", strings.TrimSpace(out))
}

// TestNestingPodman checks rootful Podman runs inside an unprivileged nested
// container on ZFS (what the app-runner template relies on), and with a GPU,
// that CDI generated inside the container gives Podman containers the GPU.
func TestNestingPodman(t *testing.T) {
	e := setup(t)
	gpu := false
	if c, err := hostinfo.NewReader().Capabilities(context.Background()); err == nil && c.NVIDIA {
		gpu = true
	}
	name := newTestContainer(t, e, containers.CreateRequest{Nesting: true, GPU: gpu})

	apt := func(args ...string) {
		t.Helper()
		execTimeout(t, e, name, 15*time.Minute, nil, append([]string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "-y", "-q"}, args...)...)
	}
	apt("update")
	apt("install", "podman", "curl", "ca-certificates")
	t.Logf("podman: %s", strings.TrimSpace(execTimeout(t, e, name, time.Minute, nil, "podman", "--version")))
	t.Logf("storage driver: %s", strings.TrimSpace(execTimeout(t, e, name, time.Minute, nil, "podman", "info", "--format", "{{.Store.GraphDriverName}}")))

	out := execTimeout(t, e, name, 10*time.Minute, nil, "podman", "run", "--rm", busyboxImage, "echo", "podman-ok")
	if !strings.Contains(out, "podman-ok") {
		t.Fatalf("podman run = %q", out)
	}

	if !gpu {
		t.Log("no GPU: skipping the CDI part")
		return
	}
	execTimeout(t, e, name, 2*time.Minute, nil, "curl", "-fsSL", "-o", "/usr/share/keyrings/nvidia-container-toolkit.asc",
		"https://nvidia.github.io/libnvidia-container/gpgkey")
	list := "deb [signed-by=/usr/share/keyrings/nvidia-container-toolkit.asc] https://nvidia.github.io/libnvidia-container/stable/deb/$(ARCH) /\n"
	execTimeout(t, e, name, time.Minute, []byte(list), "tee", "/etc/apt/sources.list.d/nvidia-container-toolkit.list")
	apt("update")
	apt("install", "nvidia-container-toolkit-base")
	execTimeout(t, e, name, 2*time.Minute, nil, "nvidia-ctk", "cdi", "generate", "--output=/etc/cdi/nvidia.yaml")
	out = execTimeout(t, e, name, 10*time.Minute, nil, "podman", "run", "--rm", "--device", "nvidia.com/gpu=all", debianImage, "nvidia-smi", "-L")
	if !strings.Contains(out, "GPU 0") {
		t.Errorf("nvidia-smi -L in podman = %q", out)
	}
	t.Logf("nvidia-smi in podman: %s", strings.TrimSpace(out))
}
