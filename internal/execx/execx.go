// Package execx is the only place Arilbox runs external programs. Programs are
// an allow-listed set resolved to absolute paths at startup; arguments are
// passed as a slice (never through a shell), the environment is fixed, every
// call has a deadline and output is bounded.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Program is an allow-listed external program.
type Program int

// Allow-listed programs. Adding one requires a reason in the commit message.
const (
	Zfs       Program = iota + 1 // ZFS datasets for container storage
	Nft                          // NAT table for the managed bridge
	Dnsmasq                      // DHCP + DNS on the managed bridge (supervised)
	NvidiaSMI                    // read-only GPU inventory for GET /host/gpus (optional)
)

var programNames = map[Program]string{
	Zfs:       "zfs",
	Nft:       "nft",
	Dnsmasq:   "dnsmasq",
	NvidiaSMI: "nvidia-smi",
}

// String returns the program's executable name.
func (p Program) String() string {
	if n, ok := programNames[p]; ok {
		return n
	}
	return fmt.Sprintf("program(%d)", int(p))
}

// Environment given to every child process; the daemon's own environment is
// never inherited.
var childEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}

const (
	// DefaultTimeout applies when Spec.Timeout is zero.
	DefaultTimeout = 30 * time.Second
	// maxOutput caps captured stdout and stderr, each.
	maxOutput = 1 << 20
	// stderrTailLen is how much stderr an Error keeps.
	stderrTailLen = 2 << 10
	// waitDelay bounds how long a killed child's pipes may stay open.
	waitDelay = 5 * time.Second
)

// Errors returned by Runner implementations.
var (
	// ErrTimeout means the command exceeded its deadline.
	ErrTimeout = errors.New("command timed out")
	// ErrUnknownProgram means the program was not resolved at startup.
	ErrUnknownProgram = errors.New("program not available")
)

// Error describes a command that ran but exited non-zero.
type Error struct {
	Program    Program
	ExitCode   int
	StderrTail string // at most the last 2 KiB; for logs only, never API responses
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s exited with status %d: %s", e.Program, e.ExitCode, strings.TrimSpace(e.StderrTail))
}

// Spec describes one command invocation.
type Spec struct {
	Program Program
	Args    []string
	Timeout time.Duration // zero means DefaultTimeout
	Stdin   []byte
}

// Output is the captured output of a command.
type Output struct {
	Stdout []byte
	Stderr []byte
}

// Runner runs commands. The rest of the code depends on this interface.
type Runner interface {
	Run(ctx context.Context, spec Spec) (Output, error)
}

// Paths maps programs to absolute executable paths.
type Paths map[Program]string

// Resolve looks up each program in the fixed child PATH. Missing required
// programs are reported together; optional ones are simply left out.
func Resolve(required, optional []Program) (Paths, error) {
	paths := make(Paths)
	var errs []error
	look := func(p Program) error {
		for _, dir := range []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
			full := dir + "/" + p.String()
			if path, err := exec.LookPath(full); err == nil {
				paths[p] = path
				return nil
			}
		}
		return fmt.Errorf("%w: %s not found in /usr/sbin, /usr/bin, /sbin or /bin", ErrUnknownProgram, p)
	}
	for _, p := range required {
		if err := look(p); err != nil {
			errs = append(errs, err)
		}
	}
	for _, p := range optional {
		_ = look(p)
	}
	return paths, errors.Join(errs...)
}

// Real runs commands with os/exec.
type Real struct {
	paths Paths
}

// NewReal returns a Runner for the resolved programs.
func NewReal(paths Paths) *Real { return &Real{paths: paths} }

// Command builds an *exec.Cmd for a long-running program (used by Supervisor).
// The command has the fixed environment and is killed when ctx ends.
func (r *Real) command(ctx context.Context, p Program, args []string) (*exec.Cmd, error) {
	path, ok := r.paths[p]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownProgram, p)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = childEnv
	cmd.WaitDelay = waitDelay
	return cmd, nil
}

// Run executes spec and waits for it to finish.
func (r *Real) Run(ctx context.Context, spec Spec) (Output, error) {
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, err := r.command(ctx, spec.Program, spec.Args)
	if err != nil {
		return Output{}, err
	}
	stdout := &limitedBuffer{max: maxOutput}
	stderr := &limitedBuffer{max: maxOutput}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if spec.Stdin != nil {
		cmd.Stdin = bytes.NewReader(spec.Stdin)
	}

	runErr := cmd.Run()
	out := Output{Stdout: stdout.Bytes(), Stderr: stderr.Bytes()}
	if runErr == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return out, fmt.Errorf("%s: %w after %s", spec.Program, ErrTimeout, timeout)
		}
		return out, fmt.Errorf("%s: %w", spec.Program, ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return out, &Error{Program: spec.Program, ExitCode: exitErr.ExitCode(), StderrTail: tail(out.Stderr, stderrTailLen)}
	}
	return out, fmt.Errorf("run %s: %w", spec.Program, runErr)
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(b)
}

// limitedBuffer keeps at most max bytes and silently drops the rest.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil // report full length so the child isn't blocked
}

func (l *limitedBuffer) Bytes() []byte { return l.buf.Bytes() }
