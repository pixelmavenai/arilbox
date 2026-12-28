package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestHelperProcess is not a real test: the other tests run the test binary
// itself as the "external program", with the mode after "--". The helper
// exits with syscall.Exit, which skips the runtime's exit hooks: under -cover
// they print a GOCOVERDIR warning to stderr (breaking the stderr assertions),
// and under -race they sleep ~1s.
func TestHelperProcess(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if i < 0 || i+1 >= len(os.Args) {
		return
	}
	switch mode := os.Args[i+1]; mode {
	case "echo-args":
		fmt.Print(strings.Join(os.Args[i+2:], "|"))
	case "echo-env":
		fmt.Print(strings.Join(os.Environ(), "\n"))
	case "cat":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "fail":
		fmt.Fprint(os.Stderr, strings.Repeat("x", 3000)+"END")
		syscall.Exit(3)
	case "flood":
		chunk := bytes.Repeat([]byte("y"), 64<<10)
		for range 40 { // 2.5 MiB
			_, _ = os.Stdout.Write(chunk)
		}
	case "sleep":
		time.Sleep(time.Minute)
	case "exit0":
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q", mode)
		syscall.Exit(2)
	}
	syscall.Exit(0)
}

func helperRunner(t *testing.T) *Real {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return NewReal(Paths{Zfs: exe})
}

func helperSpec(mode string, args ...string) Spec {
	return Spec{Program: Zfs, Args: append([]string{"-test.run=^TestHelperProcess$", "--", mode}, args...)}
}

func TestRunArgsAreNotShellInterpreted(t *testing.T) {
	hostile := []string{"a;rm -rf /", "$(id)", "`id`", "a b", "x\ny", "-rf"}
	out, err := helperRunner(t).Run(context.Background(), helperSpec("echo-args", hostile...))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out.Stdout), strings.Join(hostile, "|"); got != want {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestRunFixedEnvironment(t *testing.T) {
	t.Setenv("ARILBOX_SECRET_TEST", "leak")
	out, err := helperRunner(t).Run(context.Background(), helperSpec("echo-env"))
	if err != nil {
		t.Fatal(err)
	}
	env := strings.Split(string(out.Stdout), "\n")
	slices.Sort(env)
	if want := []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}; !slices.Equal(env, want) {
		t.Errorf("child env = %q, want %q", env, want)
	}
}

func TestRunStdin(t *testing.T) {
	out, err := helperRunner(t).Run(context.Background(), Spec{
		Program: Zfs, Args: helperSpec("cat").Args, Stdin: []byte("table ip arilbox {}"),
	})
	if err != nil || string(out.Stdout) != "table ip arilbox {}" {
		t.Fatalf("got %q, %v", out.Stdout, err)
	}
}

func TestRunExitError(t *testing.T) {
	_, err := helperRunner(t).Run(context.Background(), helperSpec("fail"))
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v, want *execx.Error", err)
	}
	if e.ExitCode != 3 || e.Program != Zfs {
		t.Errorf("got %+v", e)
	}
	if len(e.StderrTail) != stderrTailLen || !strings.HasSuffix(e.StderrTail, "END") {
		t.Errorf("stderr tail len=%d suffix ok=%v", len(e.StderrTail), strings.HasSuffix(e.StderrTail, "END"))
	}
}

func TestRunBoundedOutput(t *testing.T) {
	out, err := helperRunner(t).Run(context.Background(), helperSpec("flood"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Stdout) != maxOutput {
		t.Errorf("stdout len = %d, want %d", len(out.Stdout), maxOutput)
	}
}

func TestRunTimeout(t *testing.T) {
	spec := helperSpec("sleep")
	spec.Timeout = 200 * time.Millisecond
	start := time.Now()
	_, err := helperRunner(t).Run(context.Background(), spec)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("error = %v, want ErrTimeout", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("timeout took %s", d)
	}
}

func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := helperRunner(t).Run(ctx, helperSpec("exit0"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestRunUnknownProgram(t *testing.T) {
	_, err := NewReal(Paths{}).Run(context.Background(), Spec{Program: Nft})
	if !errors.Is(err, ErrUnknownProgram) {
		t.Fatalf("error = %v, want ErrUnknownProgram", err)
	}
}

func TestResolve(t *testing.T) {
	paths, err := Resolve(nil, []Program{Zfs, Nft, Dnsmasq})
	if err != nil {
		t.Fatalf("optional-only Resolve error = %v", err)
	}
	for p, path := range paths {
		if !strings.HasPrefix(path, "/") {
			t.Errorf("%s resolved to non-absolute %q", p, path)
		}
	}
	if _, err := Resolve([]Program{Program(99)}, nil); !errors.Is(err, ErrUnknownProgram) {
		t.Fatalf("missing required error = %v, want ErrUnknownProgram", err)
	}
}

func TestRecorder(t *testing.T) {
	boom := errors.New("boom")
	r := NewRecorder(func(s Spec) Result {
		if s.Program == Nft {
			return Result{Err: boom}
		}
		return Result{Output: Output{Stdout: []byte("ok")}}
	})
	args := []string{"list"}
	out, err := r.Run(context.Background(), Spec{Program: Zfs, Args: args})
	if err != nil || string(out.Stdout) != "ok" {
		t.Fatalf("got %q, %v", out.Stdout, err)
	}
	args[0] = "mutated"
	if _, err := r.Run(context.Background(), Spec{Program: Nft}); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want boom", err)
	}
	specs := r.Specs()
	if len(specs) != 2 || specs[0].Args[0] != "list" || specs[1].Program != Nft {
		t.Errorf("specs = %+v", specs)
	}
}

func TestSupervisorRestartsAndStops(t *testing.T) {
	var logs bytes.Buffer
	var lw atomicWriter
	lw.w = &logs
	s := NewSupervisor(helperRunner(t), Zfs, helperSpec("fail").Args, slog.New(slog.NewTextHandler(&lw, nil)))
	s.minBackoff = 10 * time.Millisecond
	s.maxBackoff = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	deadline := time.After(10 * time.Second)
	for lw.count.Load() < 6 { // ~3 starts + 3 restart warnings
		select {
		case <-deadline:
			t.Fatalf("supervisor did not restart; logs:\n%s", lw.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v after cancel", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("supervisor did not stop")
	}
}

func TestSupervisorKillsChildOnCancel(t *testing.T) {
	s := NewSupervisor(helperRunner(t), Zfs, helperSpec("sleep").Args, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := s.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("Run took %s after cancel", d)
	}
}

func TestSupervisorUnknownProgram(t *testing.T) {
	s := NewSupervisor(NewReal(Paths{}), Dnsmasq, nil, slog.New(slog.DiscardHandler))
	if err := s.Run(context.Background()); !errors.Is(err, ErrUnknownProgram) {
		t.Fatalf("error = %v, want ErrUnknownProgram", err)
	}
}

// atomicWriter is a log sink safe to read while the supervisor writes.
type atomicWriter struct {
	mu    sync.Mutex
	w     *bytes.Buffer
	count atomic.Int64
}

func (a *atomicWriter) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.count.Add(1)
	return a.w.Write(p)
}

func (a *atomicWriter) String() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.w.String()
}

// startHelper starts the helper binary in "sleep" mode with args, as a
// leftover from an earlier daemon would be, and reaps it when it exits.
func startHelper(t *testing.T, args []string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	return cmd, done
}

func TestSupervisorStopsLeftoverCopy(t *testing.T) {
	args := helperSpec("sleep", "--interface=arilbox-test-stale").Args
	_, leftover := startHelper(t, args)
	// Same program, other arguments (like Debian's lxcbr0 dnsmasq): untouched.
	_, other := startHelper(t, helperSpec("sleep", "--interface=lxcbr0").Args)

	s := NewSupervisor(helperRunner(t), Zfs, args, slog.New(slog.DiscardHandler))
	// The leftover must be gone before the supervisor's own child starts.
	deadline := time.Now().Add(10 * time.Second)
	for len(s.findStale(s.runner.paths[Zfs])) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // the helper's /proc entry appears after exec
	}
	s.killStale(context.Background())
	select {
	case <-leftover:
	case <-time.After(10 * time.Second):
		t.Fatal("leftover copy still runs")
	}
	select {
	case <-other:
		t.Fatal("process with other arguments was stopped")
	default:
	}
}

func TestSupervisorStaleMatching(t *testing.T) {
	root := t.TempDir()
	write := func(pid, cmdline string) {
		if err := os.MkdirAll(root+"/"+pid, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(root+"/"+pid+"/cmdline", []byte(cmdline), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--keep-in-foreground", "--interface=arilbox0"}
	write("100", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=arilbox0\x00")
	write("101", "dnsmasq\x00--keep-in-foreground\x00--interface=arilbox0\x00")
	write("102", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=lxcbr0\x00")
	write("103", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=arilbox0\x00--extra\x00")
	write("104", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00")
	write("105", "/usr/bin/other\x00--keep-in-foreground\x00--interface=arilbox0\x00")
	write("106", "") // zombie
	write("self", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=arilbox0\x00")

	s := NewSupervisor(NewReal(Paths{Dnsmasq: "/usr/sbin/dnsmasq"}), Dnsmasq, args, slog.New(slog.DiscardHandler))
	s.procRoot = root
	var sent []string
	s.signal = func(pid int, sig syscall.Signal) error {
		sent = append(sent, fmt.Sprintf("%d:%s", pid, sig))
		if err := os.WriteFile(fmt.Sprintf("%s/%d/cmdline", root, pid), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	s.killStale(context.Background())
	want := []string{"100:terminated", "101:terminated"}
	if !slices.Equal(sent, want) {
		t.Errorf("signals = %v, want %v", sent, want)
	}
}

// With IdentifyBy, a copy with other extra arguments (another lease file)
// matches too, but only if it has every identifying argument.
func TestSupervisorStaleIdentifyBy(t *testing.T) {
	root := t.TempDir()
	write := func(pid, cmdline string) {
		if err := os.MkdirAll(root+"/"+pid, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(root+"/"+pid+"/cmdline", []byte(cmdline), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--keep-in-foreground", "--interface=arilbox0", "--dhcp-leasefile=/new/leases"}
	write("100", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=arilbox0\x00--dhcp-leasefile=/old/leases\x00")
	write("101", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=lxcbr0\x00--dhcp-leasefile=/old/leases\x00")
	write("102", "/usr/sbin/dnsmasq\x00--interface=arilbox0\x00") // not foreground: someone else's
	write("103", "/usr/bin/other\x00--keep-in-foreground\x00--interface=arilbox0\x00")
	write("104", "/usr/sbin/dnsmasq\x00--keep-in-foreground\x00--interface=arilbox0-x\x00")

	s := NewSupervisor(NewReal(Paths{Dnsmasq: "/usr/sbin/dnsmasq"}), Dnsmasq, args, slog.New(slog.DiscardHandler)).
		IdentifyBy("--keep-in-foreground", "--interface=arilbox0")
	s.procRoot = root
	var sent []string
	s.signal = func(pid int, sig syscall.Signal) error {
		sent = append(sent, fmt.Sprintf("%d:%s", pid, sig))
		if err := os.WriteFile(fmt.Sprintf("%s/%d/cmdline", root, pid), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	s.killStale(context.Background())
	if want := []string{"100:terminated"}; !slices.Equal(sent, want) {
		t.Errorf("signals = %v, want %v", sent, want)
	}
}
