//go:build lxc_integration

// Integration tests for the container lifecycle on a real Debian 13 host:
// real ZFS datasets (under tank/arilbox/test), real LXC containers
// (arilbox-test-it-*), and an isolated test bridge with dnsmasq and NAT.
//
// Run (as root, serially):
//
//	sudo -E env "PATH=$PATH" go test -tags lxc_integration -p 1 -count=1 ./...
package tests

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/arilxc/lxcgo"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/execx"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/netx"
	"github.com/pixelmavenai/arilbox/internal/storage"
	"github.com/pixelmavenai/arilbox/internal/testutil"
)

const testPool = "test-zfs"

type env struct {
	backend *lxcgo.Backend
	storage *storage.Manager
	runner  *jobs.Runner
	svc     *containers.Service
	net     *netx.Manager
	run     *execx.Real
	logDir  string
	conn    *sql.DB
}

// setup builds the same component graph as arilboxd, on the test network
// and test dataset. Everything is torn down in t.Cleanup.
func setup(t *testing.T) *env {
	t.Helper()
	testutil.RequireRoot(t)
	testutil.RequireLXC(t)
	testutil.RequireZFS(t)
	testutil.CleanLeftovers(t)

	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	paths, err := execx.Resolve([]execx.Program{execx.Zfs, execx.Nft, execx.Dnsmasq}, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := execx.NewReal(paths)

	// dnsmasq (its own user) and the containers' root (uid 100000, for
	// volume bind mounts) must traverse into dataDir; t.TempDir creates its
	// directories 0700, so open them up like the daemon's data_dir (0711).
	dataDir := t.TempDir()
	for _, d := range []string{filepath.Dir(dataDir), dataDir} {
		if err := os.Chmod(d, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	pool := core.StorageConfig{Name: testPool, Type: core.StorageZFS, Dataset: testutil.TestDataset}
	st := storage.New(run, []core.StorageConfig{pool}, storage.WithVolumesDir(filepath.Join(dataDir, "volumes")))
	if err := st.EnsureRoots(ctx); err != nil {
		t.Fatalf("EnsureRoots: %v", err)
	}
	netCfg, err := netx.ParseConfig(testutil.TestBridge, testutil.TestSubnet, testutil.TestNftTable, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	nm := netx.NewManager(netCfg, run, log)
	if err := nm.Setup(ctx); err != nil {
		t.Fatalf("network Setup: %v", err)
	}
	t.Cleanup(func() { teardownNetwork(t, run, netCfg) })

	dhcpDone := make(chan struct{})
	go func() {
		defer close(dhcpDone)
		if err := nm.RunDHCP(ctx, run); err != nil {
			t.Errorf("dnsmasq: %v", err)
		}
	}()
	t.Cleanup(func() { cancel(); <-dhcpDone })

	logDir := filepath.Join(t.TempDir(), "log")
	backend, err := lxcgo.New(lxcgo.Options{LogDir: logDir, Bridge: testutil.TestBridge, Logger: log, IPTimeout: 90 * time.Second})
	if err != nil {
		t.Fatal(err)
	}

	conn, err := db.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	runner := jobs.NewRunner(jobs.NewSQLStore(conn), jobs.Options{Logger: log})
	runner.Start(ctx)
	t.Cleanup(func() { cancel(); runner.Wait() })

	svc := containers.New(containers.Options{
		Backend: backend, Storage: st, Jobs: runner, Store: containers.NewStore(conn),
		Bridge: testutil.TestBridge, DefaultStorage: testPool,
		DefaultTpl: arilxc.Template{Distro: "debian", Release: "13"},
		RootfsPath: backend.RootfsPath,
		PrepareRootfs: func(n core.ContainerName) error {
			return os.MkdirAll(backend.RootfsPath(n), 0o755)
		},
		GPUAvailable: func(ctx context.Context) bool {
			c, err := hostinfo.NewReader().Capabilities(ctx)
			return err == nil && c.NVIDIA
		},
		Logger: log,
	})
	return &env{backend: backend, storage: st, runner: runner, svc: svc, net: nm, run: run, logDir: logDir, conn: conn}
}

func teardownNetwork(t *testing.T, run *execx.Real, cfg netx.Config) {
	if !strings.HasPrefix(cfg.Bridge, testutil.TestPrefix) {
		panic("refusing to delete non-test bridge " + cfg.Bridge)
	}
	ctx, cancel := testutil.CleanupCtx()
	defer cancel()
	if _, err := run.Run(ctx, cfg.NftDeleteSpec()); err != nil {
		t.Logf("delete nft table: %v", err)
	}
	if link, err := netlink.LinkByName(cfg.Bridge); err == nil {
		if err := netlink.LinkDel(link); err != nil {
			t.Logf("delete bridge: %v", err)
		}
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func (e *env) wait(t *testing.T, id string, d time.Duration) jobs.Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	err := e.runner.Follow(ctx, id, 0, func(ev jobs.Event) error {
		if ev.Type == jobs.EventLog {
			t.Logf("[job %s] %s", ev.Step, ev.Message)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("follow job: %v", err)
	}
	j, err := e.runner.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (e *env) mustSucceed(t *testing.T, what string, id string, err error, d time.Duration) jobs.Job {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	j := e.wait(t, id, d)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("%s job %s: %s (%s at %s)", what, j.Status, j.Error, j.ErrorCode, j.ErrorStep)
	}
	return j
}

func execOK(t *testing.T, b *lxcgo.Backend, name core.ContainerName, cmd ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := b.Exec(ctx, name, cmd, nil)
	if err != nil {
		t.Fatalf("exec %v: %v", cmd, err)
	}
	if out.ExitCode != 0 {
		t.Fatalf("exec %v: exit %d\nstdout: %s\nstderr: %s", cmd, out.ExitCode, out.Stdout, out.Stderr)
	}
	return string(out.Stdout)
}

func TestContainerLifecycle(t *testing.T) {
	e := setup(t)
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

	// Create (first run downloads the image).
	id, err := e.svc.Create(context.Background(), containers.CreateRequest{
		Name: name, Limits: arilxc.Limits{Cores: 1, MemoryMB: 512},
	})
	e.mustSucceed(t, "create", id, err, 15*time.Minute)

	// Config as specified, nothing inherited from /etc/lxc/default.conf.
	cfg, err := os.ReadFile(filepath.Join(e.backend.LXCPath(), raw, "config"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"lxc.idmap = u 0 100000 65536", "lxc.idmap = g 0 100000 65536",
		"lxc.apparmor.profile = generated", "lxc.apparmor.allow_nesting = 0",
		"lxc.net.0.link = " + testutil.TestBridge, "lxc.cgroup2.memory.max = 536870912",
		"lxc.cgroup2.cpu.max = 100000 100000",
	} {
		if !strings.Contains(string(cfg), want+"\n") {
			t.Errorf("config lacks %q", want)
		}
	}
	if strings.Contains(string(cfg), "lxcbr0") || strings.Contains(string(cfg), "allow_nesting = 1") {
		t.Errorf("config inherited host defaults:\n%s", cfg)
	}
	if strings.Contains(string(cfg), "xx:xx") {
		t.Error("hwaddr template was not filled in")
	}
	for _, line := range strings.Split(string(cfg), "\n") {
		if strings.HasPrefix(line, "lxc.include") && !strings.Contains(line, "/usr/share/lxc/config/") {
			t.Errorf("unexpected include: %s", line)
		}
	}
	if out, err := testutil.Run(execx.Zfs, "get", "-H", "-o", "value", "mountpoint", "--",
		testutil.TestDataset+"/containers/"+raw); err != nil || strings.TrimSpace(out) != e.backend.RootfsPath(name) {
		t.Errorf("dataset mountpoint = %q, %v; want %s", out, err, e.backend.RootfsPath(name))
	}

	// Start: running, IPv4 from the test subnet.
	id, err = e.svc.Start(context.Background(), name)
	e.mustSucceed(t, "start", id, err, 3*time.Minute)
	info, err := e.svc.Get(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if info.State != arilxc.StateRunning || len(info.IPv4) == 0 || !strings.HasPrefix(info.IPv4[0], "10.89.0.") {
		t.Fatalf("after start: state=%s ipv4=%v (want 10.89.0.x from %s)", info.State, info.IPv4, testutil.TestBridge)
	}
	t.Logf("container %s has IPv4 %s", raw, info.IPv4[0])
	// Runtime stats come from the container's cgroup: a booted systemd has
	// used some CPU and memory. (The UI showed "CPU time 0 s" on a v1.0 test.)
	t.Logf("cpu_usage_ns=%d memory_bytes=%d", info.CPUUsageNs, info.MemoryBytes)
	if info.CPUUsageNs == 0 || info.MemoryBytes == 0 {
		t.Errorf("runtime stats missing: cpu_usage_ns=%d memory_bytes=%d", info.CPUUsageNs, info.MemoryBytes)
	}

	// Unprivileged.
	if got := strings.Fields(execOK(t, e.backend, name, "cat", "/proc/self/uid_map")); strings.Join(got, " ") != "0 100000 65536" {
		t.Errorf("uid_map = %q, want 0 100000 65536", got)
	}
	// Limits visible inside.
	if got := strings.TrimSpace(execOK(t, e.backend, name, "cat", "/sys/fs/cgroup/memory.max")); got != "536870912" {
		t.Errorf("memory.max inside = %q", got)
	}
	// DNS and outbound HTTP through the NAT.
	execOK(t, e.backend, name, "getent", "hosts", "deb.debian.org")
	execOK(t, e.backend, name, "timeout", "120", "apt-get", "update", "-q")

	// Console: a real login shell on a pty with job control.
	checkConsole(t, e.backend, name)

	// Restart and stop.
	id, err = e.svc.Restart(context.Background(), name)
	e.mustSucceed(t, "restart", id, err, 3*time.Minute)
	id, err = e.svc.Stop(context.Background(), name, 30*time.Second)
	e.mustSucceed(t, "stop", id, err, 2*time.Minute)
	if info, _ := e.svc.Get(context.Background(), name); info.State != arilxc.StateStopped {
		t.Errorf("after stop: %s", info.State)
	}

	// Delete: nothing left.
	id, err = e.svc.Delete(context.Background(), name, false, false)
	e.mustSucceed(t, "delete", id, err, 3*time.Minute)
	testutil.AssertNoLeftovers(t, raw)
}

// failAfterCreate creates the container for real and then fails, so the
// create job has to compensate a real rootfs and dataset.
type failAfterCreate struct{ *lxcgo.Backend }

func (f failAfterCreate) Create(ctx context.Context, spec arilxc.CreateSpec) error {
	if err := f.Backend.Create(ctx, spec); err != nil {
		return err
	}
	return errors.New("injected failure after create")
}

func TestCreateFailureLeavesNothing(t *testing.T) {
	e := setup(t)
	raw := testutil.TestName(t)
	name, _ := core.ParseContainerName(raw)
	t.Cleanup(func() {
		if err := testutil.DestroyEverything(raw); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})

	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	svc := containers.New(containers.Options{
		Backend: failAfterCreate{e.backend}, Storage: e.storage, Jobs: e.runner, Store: containers.NewStore(conn),
		Bridge: testutil.TestBridge, DefaultStorage: testPool,
		DefaultTpl: arilxc.Template{Distro: "debian", Release: "13"},
		RootfsPath: e.backend.RootfsPath,
		PrepareRootfs: func(n core.ContainerName) error {
			return os.MkdirAll(e.backend.RootfsPath(n), 0o755)
		},
	})
	id, err := svc.Create(context.Background(), containers.CreateRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	j := e.wait(t, id, 15*time.Minute)
	if j.Status != jobs.StatusFailed || j.ErrorStep != "create_rootfs" || j.ErrorCode == jobs.CodeRollbackIncomplete {
		t.Fatalf("job = %s code=%s step=%s: %s", j.Status, j.ErrorCode, j.ErrorStep, j.Error)
	}
	testutil.AssertNoLeftovers(t, raw)
}

func TestNetworkSetupIdempotent(t *testing.T) {
	e := setup(t)
	ctx := testutil.Ctx(t, time.Minute)
	if err := e.net.Setup(ctx); err != nil {
		t.Fatalf("second Setup: %v", err)
	}
	link, err := netlink.LinkByName(testutil.TestBridge)
	if err != nil {
		t.Fatal(err)
	}
	addrs, _ := netlink.AddrList(link, netlink.FAMILY_V4)
	if len(addrs) != 1 || addrs[0].IPNet.String() != testutil.TestSubnet {
		t.Errorf("bridge addresses = %v, want exactly %s", addrs, testutil.TestSubnet)
	}
	out, err := testutil.Run(execx.Nft, "list", "table", "ip", testutil.TestNftTable)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "masquerade"); n != 1 {
		t.Errorf("%d masquerade rules after two setups, want 1:\n%s", n, out)
	}
}

// consoleReader collects console output in the background.
type consoleReader struct {
	mu      sync.Mutex
	out     strings.Builder
	readErr error
	eof     chan struct{}
	diag    func() string // extra failure diagnostics
}

func readConsole(con arilxc.Console) *consoleReader {
	cr := &consoleReader{eof: make(chan struct{})}
	go func() {
		defer close(cr.eof)
		buf := make([]byte, 4096)
		for {
			n, err := con.Read(buf)
			cr.mu.Lock()
			cr.out.Write(buf[:n])
			if err != nil {
				cr.readErr = err
			}
			cr.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return cr
}

func (cr *consoleReader) waitFor(t *testing.T, want string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		cr.mu.Lock()
		ok := strings.Contains(cr.out.String(), want)
		cr.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	cr.mu.Lock()
	out, readErr := cr.out.String(), cr.readErr
	cr.mu.Unlock()
	extra := ""
	if cr.diag != nil {
		extra = cr.diag()
	}
	t.Fatalf("console output never contained %q; read error: %v; got:\n%s\n--- diagnostics:\n%s", want, readErr, out, extra)
}

func checkConsole(t *testing.T, b *lxcgo.Backend, name core.ContainerName) {
	t.Helper()
	con, err := b.Console(context.Background(), name, arilxc.TermSize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatalf("Console: %v", err)
	}
	cr := readConsole(con)
	// On failure: which processes run in the container and what their stdio is.
	cr.diag = func() string {
		const script = `for p in /proc/[0-9]*; do printf '%s %s\n' "${p#/proc/}" "$(tr '\0' ' ' < $p/cmdline 2>/dev/null)"; ls -l $p/fd/0 $p/fd/1 2>/dev/null | sed 's/^/    /'; done; ls -la /dev/pts /dev/ptmx`
		out, err := b.Exec(context.Background(), name, []string{"/bin/sh", "-c", script}, nil)
		return fmt.Sprintf("exec err=%v exit=%d\n%s%s", err, out.ExitCode, out.Stdout, out.Stderr)
	}
	write := func(s string) {
		if _, err := con.Write([]byte(s)); err != nil {
			t.Fatalf("console write: %v", err)
		}
	}
	// Arithmetic so the echoed input cannot match by itself.
	write("echo answer-$((6*7)) $(id -u) $(stty size)\r")
	cr.waitFor(t, "answer-42 0 30 100", 10*time.Second)
	if err := con.Resize(arilxc.TermSize{Cols: 120, Rows: 40}); err != nil {
		t.Fatal(err)
	}
	write("echo size-$(stty size | tr ' ' x)\r")
	cr.waitFor(t, "size-40x120", 5*time.Second)
	// Ctrl-C must reach the foreground job: the pty is the controlling tty.
	write("sleep 60\r")
	time.Sleep(500 * time.Millisecond)
	write("\x03")
	write("echo after-$((1+1))\r")
	cr.waitFor(t, "after-2", 5*time.Second)

	start := time.Now()
	if err := con.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %v: the shell did not exit on hangup and had to be killed", d)
	}
	select {
	case <-cr.eof:
	case <-time.After(5 * time.Second):
		t.Error("console Read did not end after Close")
	}
}
