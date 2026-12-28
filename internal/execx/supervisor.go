package execx

import (
	"context"
	"errors"
	"log/slog"
	"syscall"
	"time"
)

// Supervisor keeps one long-running program alive (e.g. dnsmasq in the
// foreground), restarting it with exponential backoff when it exits. It runs
// until its context is cancelled; the child is killed with the context.
type Supervisor struct {
	runner     *Real
	program    Program
	args       []string
	log        *slog.Logger
	minBackoff time.Duration
	maxBackoff time.Duration
	staleKeys  []string                                // see IdentifyBy; nil: the exact args
	procRoot   string                                  // "/proc"; tests may point elsewhere
	signal     func(pid int, sig syscall.Signal) error // syscall.Kill; tests may replace it
}

// NewSupervisor returns a Supervisor for program with fixed args.
func NewSupervisor(r *Real, p Program, args []string, log *slog.Logger) *Supervisor {
	return &Supervisor{
		runner:     r,
		program:    p,
		args:       append([]string(nil), args...),
		log:        log,
		minBackoff: time.Second,
		maxBackoff: 30 * time.Second,
		procRoot:   "/proc",
		signal:     syscall.Kill,
	}
}

// IdentifyBy sets the arguments that identify a leftover copy of this
// program (see killStale): a running copy of the same program whose command
// line contains every one of keys is stopped before the first start. Without
// it only an exact copy of the arguments matches, which misses a leftover
// whose other arguments differ, such as another lease file. Every key must
// also be one of the program's own args.
func (s *Supervisor) IdentifyBy(keys ...string) *Supervisor {
	s.staleKeys = append([]string(nil), keys...)
	return s
}

// Run starts the program and blocks until ctx is cancelled. Leftover copies
// of the program with the same arguments are stopped first (see killStale).
// A child that stays up for over a minute resets the backoff. Run returns an error only if
// the program cannot be started at all on the first attempt.
func (s *Supervisor) Run(ctx context.Context) error {
	s.killStale(ctx)
	backoff := s.minBackoff
	first := true
	for {
		started := time.Now()
		err := s.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if first && errors.Is(err, ErrUnknownProgram) {
			return err
		}
		first = false
		if time.Since(started) > time.Minute {
			backoff = s.minBackoff
		}
		s.log.WarnContext(ctx, "supervised program exited; restarting",
			slog.String("program", s.program.String()),
			slog.Any("error", err),
			slog.Duration("backoff", backoff))
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		backoff = min(backoff*2, s.maxBackoff)
	}
}

func (s *Supervisor) runOnce(ctx context.Context) error {
	cmd, err := s.runner.command(ctx, s.program, s.args)
	if err != nil {
		return err
	}
	stderr := &limitedBuffer{max: 64 << 10}
	cmd.Stderr = stderr
	s.log.InfoContext(ctx, "starting supervised program", slog.String("program", s.program.String()))
	if err := cmd.Run(); err != nil {
		var exitTail string
		if b := stderr.Bytes(); len(b) > 0 {
			exitTail = tail(b, stderrTailLen)
		}
		return &Error{Program: s.program, ExitCode: cmd.ProcessState.ExitCode(), StderrTail: exitTail}
	}
	return errors.New("exited with status 0")
}
