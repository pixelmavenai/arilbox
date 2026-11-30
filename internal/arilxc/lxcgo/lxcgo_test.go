package lxcgo

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	lxc "github.com/lxc/go-lxc"
	"golang.org/x/sys/unix"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
)

func TestMapState(t *testing.T) {
	tests := map[lxc.State]arilxc.State{
		lxc.STOPPED:  arilxc.StateStopped,
		lxc.STARTING: arilxc.StateStarting,
		lxc.RUNNING:  arilxc.StateRunning,
		lxc.THAWED:   arilxc.StateRunning,
		lxc.STOPPING: arilxc.StateStopping,
		lxc.FREEZING: arilxc.StateFrozen,
		lxc.FROZEN:   arilxc.StateFrozen,
		lxc.ABORTING: arilxc.StateError,
		lxc.State(0): arilxc.StateError,
	}
	for in, want := range tests {
		if got := mapState(in); got != want {
			t.Errorf("mapState(%v) = %s, want %s", in, got, want)
		}
	}
}

func TestCPUUsageNs(t *testing.T) {
	if got := cpuUsageNs([]string{"usage_usec 1500", "user_usec 1000"}); got != 1500000 {
		t.Errorf("got %d", got)
	}
	if got := cpuUsageNs([]string{"garbage"}); got != 0 {
		t.Errorf("got %d for garbage", got)
	}
}

func TestExitCode(t *testing.T) {
	for status, want := range map[int]int{0: 0, 1 << 8: 1, 3 << 8: 3, 9: 137, 15: 143} {
		if got := exitCode(status); got != want {
			t.Errorf("exitCode(%#x) = %d, want %d", status, got, want)
		}
	}
}

func TestBoundedTimeout(t *testing.T) {
	if got := boundedTimeout(context.Background(), time.Minute); got != time.Minute {
		t.Errorf("no deadline: %s", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got := boundedTimeout(ctx, time.Minute); got > 5*time.Second || got < 4*time.Second {
		t.Errorf("5s deadline: %s", got)
	}
	past, cancel2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	defer cancel2()
	if got := boundedTimeout(past, time.Minute); got != time.Second {
		t.Errorf("past deadline: %s, want 1s floor", got)
	}
}

func TestNewAndPaths(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(Options{LogDir: "relative"}); err == nil {
		t.Error("relative log dir accepted")
	}
	b, err := New(Options{LXCPath: filepath.Join(dir, "lxc"), LogDir: filepath.Join(dir, "log", "lxc")})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(dir, "log", "lxc")); err != nil || !st.IsDir() {
		t.Fatalf("log dir not created: %v", err)
	}
	n, _ := core.ParseContainerName("web")
	if got := b.RootfsPath(n); got != filepath.Join(dir, "lxc", "web", "rootfs") {
		t.Errorf("RootfsPath = %s", got)
	}
	if got := b.LogPath(n); got != filepath.Join(dir, "log", "lxc", "web.log") {
		t.Errorf("LogPath = %s", got)
	}
}

func TestLogTail(t *testing.T) {
	dir := t.TempDir()
	b, err := New(Options{LXCPath: dir, LogDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := core.ParseContainerName("web")
	if got := b.LogTail(n, 5); got != nil {
		t.Errorf("missing log gave %q", got)
	}
	var lines []string
	for i := range 100 {
		lines = append(lines, strings.Repeat("x", i))
	}
	if err := os.WriteFile(b.LogPath(n), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := b.LogTail(n, 3)
	if len(got) != 3 || got[2] != lines[99] || got[0] != lines[97] {
		t.Errorf("LogTail = %d lines, last %q", len(got), got[len(got)-1])
	}
}

func TestOperationsOnMissingContainer(t *testing.T) {
	// Uses an empty temp LXC path; needs no root and touches nothing real.
	dir := t.TempDir()
	b, err := New(Options{LXCPath: dir, LogDir: dir, Bridge: "arilbox0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	n, _ := core.ParseContainerName("ghost")
	if _, err := b.Info(ctx, n); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("Info error = %v, want not found", err)
	}
	list, err := b.List(ctx)
	if err != nil || len(list) != 0 {
		t.Errorf("List = %v, %v; want empty", list, err)
	}
	err = b.Create(ctx, arilxc.CreateSpec{Name: n, Template: arilxc.Template{Distro: "debian", Release: "13"}})
	if err == nil || !strings.Contains(err.Error(), "not prepared") {
		t.Errorf("Create without rootfs dir error = %v", err)
	}
	if err := b.Create(ctx, arilxc.CreateSpec{Name: n, Template: arilxc.Template{Distro: "arch", Release: "x"}}); err == nil {
		t.Error("Create accepted a template outside the allow-list")
	}
}

func TestHelperPath(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", "/usr/sbin:/usr/bin:/sbin:/bin"},
		{"/home/u/go/bin:/usr/bin:/bin", "/usr/sbin:/usr/bin:/sbin:/bin:/home/u/go/bin"},
		{"/usr/local/go/bin::relative:/usr/sbin", "/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin"},
		{"/a:/a", "/usr/sbin:/usr/bin:/sbin:/bin:/a"},
	}
	for _, tt := range tests {
		if got := helperPath(tt.in); got != tt.want {
			t.Errorf("helperPath(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestOpenPTYAndResize(t *testing.T) {
	master, slave, err := openPTY()
	if err != nil {
		t.Fatalf("openPTY: %v", err)
	}
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	if err := setWinsize(master, arilxc.TermSize{Cols: 132, Rows: 43}); err != nil {
		t.Fatal(err)
	}
	ws, err := unix.IoctlGetWinsize(int(slave.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Col != 132 || ws.Row != 43 {
		t.Fatalf("slave winsize = %+v, %v; want 132x43", ws, err)
	}
	if err := setWinsize(master, arilxc.TermSize{}); err != nil {
		t.Fatal(err)
	}
	if ws, _ := unix.IoctlGetWinsize(int(slave.Fd()), unix.TIOCGWINSZ); ws.Col != 80 || ws.Row != 24 {
		t.Errorf("zero size gave %dx%d, want 80x24", ws.Col, ws.Row)
	}
	// Input written to the master arrives at the slave (canonical mode: a line).
	if _, err := master.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, err := slave.Read(buf)
	if err != nil || string(buf[:n]) != "hello\n" {
		t.Fatalf("slave read %q, %v", buf[:n], err)
	}
	// Closing the slave makes the master read end as io.EOF.
	_ = slave.Close()
	c := &console{master: master, done: make(chan struct{})}
	for {
		if _, err := c.Read(buf); err != nil {
			if err != io.EOF {
				t.Fatalf("read after slave close: %v, want io.EOF", err)
			}
			break
		}
	}
}

// Close must interrupt a Read that is waiting for output that never comes.
func TestConsoleCloseInterruptsRead(t *testing.T) {
	master, slave, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slave.Close() }()
	done := make(chan struct{})
	close(done) // no attached process to wait for
	c := &console{master: master, done: done, log: slog.New(slog.DiscardHandler)}
	readErr := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 8))
		readErr <- err
	}()
	time.Sleep(50 * time.Millisecond) // let Read block
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-readErr:
		if err != io.EOF {
			t.Errorf("Read after Close = %v, want io.EOF", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not interrupt Read")
	}
}

func TestOpenPTYInRejectsEscapesAndNonDevpts(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dev", "pts"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An absolute symlink must resolve inside root, not to the host's /dev/ptmx.
	if err := os.Symlink("/dev/ptmx", filepath.Join(root, "dev", "pts", "ptmx")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openPTYIn(root); err == nil {
		t.Error("symlink to /dev/ptmx was followed out of the root")
	}
	if err := os.Remove(filepath.Join(root, "dev", "pts", "ptmx")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "dev", "pts", "ptmx"), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openPTYIn(root); err == nil || !strings.Contains(err.Error(), "not a devpts ptmx") {
		t.Errorf("regular file accepted as ptmx: %v", err)
	}
	// The host's /dev/ptmx is 5:2 but on devtmpfs, not devpts.
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("cannot open /dev/ptmx: %v", err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := checkPtmx(fd); err == nil {
		t.Error("devtmpfs /dev/ptmx accepted as a devpts ptmx")
	}
	if _, _, err := openContainerPTY(0); err == nil {
		t.Error("init pid 0 accepted")
	}
}
