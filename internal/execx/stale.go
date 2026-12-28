package execx

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"
)

// staleGrace is how long a stale copy gets to exit after SIGTERM before it is
// sent SIGKILL.
const staleGrace = 5 * time.Second

// killStale stops leftover copies of the supervised program: processes
// running this program with exactly these arguments, or with every argument
// set by IdentifyBy. They are
// left behind when an earlier daemon was killed hard (SIGKILL, a closed
// terminal), and they keep the ports the new child needs. A parent-death
// signal cannot prevent this: dnsmasq drops privileges, and Linux clears the
// parent-death signal when a process changes its credentials.
//
// Matching on the full argument list, or on identifying arguments (for
// dnsmasq: our bridge and its address), means no other instance of the
// program is ever touched.
func (s *Supervisor) killStale(ctx context.Context) {
	path := s.runner.paths[s.program]
	for _, pid := range s.findStale(path) {
		log := s.log.With(slog.String("program", s.program.String()), slog.Int("pid", pid))
		log.WarnContext(ctx, "stopping leftover copy of supervised program")
		if err := s.signal(pid, syscall.SIGTERM); err != nil {
			log.WarnContext(ctx, "cannot stop leftover program", slog.Any("error", err))
			continue
		}
		if s.waitGone(ctx, pid, path, staleGrace) {
			continue
		}
		if err := s.signal(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			log.WarnContext(ctx, "cannot kill leftover program", slog.Any("error", err))
			continue
		}
		s.waitGone(ctx, pid, path, staleGrace)
	}
}

// findStale lists the PIDs in procRoot that are leftover copies (matches).
func (s *Supervisor) findStale(path string) []int {
	if path == "" {
		return nil
	}
	entries, err := os.ReadDir(s.procRoot)
	if err != nil {
		return nil
	}
	self := os.Getpid()
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		if s.matches(pid, path) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// matches reports whether pid's command line is path (or the program's name)
// followed by exactly s.args, or, with IdentifyBy, by arguments that include
// every key. A zombie has an empty command line and never matches.
func (s *Supervisor) matches(pid int, path string) bool {
	b, err := os.ReadFile(filepath.Join(s.procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil || len(b) == 0 {
		return false
	}
	argv := bytes.Split(bytes.TrimSuffix(b, []byte{0}), []byte{0})
	if a0 := string(argv[0]); a0 != path && a0 != s.program.String() {
		return false
	}
	if len(s.staleKeys) > 0 {
		return !slices.ContainsFunc(s.staleKeys, func(k string) bool {
			return !slices.ContainsFunc(argv[1:], func(a []byte) bool { return string(a) == k })
		})
	}
	if len(argv)-1 != len(s.args) {
		return false
	}
	return slices.EqualFunc(argv[1:], s.args, func(a []byte, b string) bool { return string(a) == b })
}

// waitGone polls until pid is no longer a leftover copy, for at most d.
func (s *Supervisor) waitGone(ctx context.Context, pid int, path string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if !s.matches(pid, path) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}
