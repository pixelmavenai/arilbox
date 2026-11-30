package lxcgo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"syscall"
	"time"

	lxc "github.com/lxc/go-lxc"
	"golang.org/x/sys/unix"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
)

// consoleScript starts the best available login shell. It is a constant: no
// request data is ever part of it. The shell needs the pty as its
// controlling terminal for Ctrl-C and job control. liblxc's attach usually
// sets that up already (opening /dev/tty then succeeds); only if not, setsid
// -c starts a new session that takes the pty. If setsid forks and exits
// early, that is fine: the session ends when the pty closes.
const consoleScript = `if command -v bash >/dev/null 2>&1; then sh=bash; else sh=sh; fi
if (: </dev/tty) 2>/dev/null; then exec "$sh" -l; fi
if command -v setsid >/dev/null 2>&1; then exec setsid -c "$sh" -l; fi
exec "$sh" -l`

// consoleEnv returns the whole environment of the console shell.
func consoleEnv() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"TERM=xterm-256color", "HOME=/root", "LANG=C.UTF-8",
	}
}

// closeGrace is how long Close waits for the attached process to exit after
// the hangup before killing it.
const closeGrace = 3 * time.Second

// Console starts a login shell as root in the container on a new pty.
func (b *Backend) Console(ctx context.Context, name core.ContainerName, size arilxc.TermSize) (arilxc.Console, error) {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return nil, err
	}
	defer release(c)
	if mapState(c.State()) != arilxc.StateRunning {
		return nil, fmt.Errorf("%w: %s is not running", arilxc.ErrWrongState, name)
	}
	// The pty must come from the container's own devpts instance: AppArmor
	// re-checks inherited fds when the shell starts under the container's
	// profile, and a host /dev/pts device would be revoked (the shell then
	// has no terminal and the session ends at once). lxc-attach does the same.
	master, slave, err := openContainerPTY(c.InitPid())
	if err != nil {
		return nil, fmt.Errorf("console %s: %w", name, err)
	}
	if err := setWinsize(master, size); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, fmt.Errorf("console %s: %w", name, err)
	}

	opts := lxc.DefaultAttachOptions
	opts.ClearEnv = true
	opts.Env = consoleEnv()
	opts.Cwd = "/root"
	opts.StdinFd = slave.Fd()
	opts.StdoutFd = slave.Fd()
	opts.StderrFd = slave.Fd()
	pid, err := c.RunCommandNoWait([]string{"/bin/sh", "-c", consoleScript}, opts)
	// Only the shell keeps the slave open from here on, so reading the
	// master returns EIO once the shell and its children are gone.
	_ = slave.Close()
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("console %s: %w", name, err)
	}
	b.log.InfoContext(ctx, "console opened", slog.String("name", name.String()), slog.Int("pid", pid))
	con := &console{master: master, pid: pid, done: make(chan struct{}), log: b.log, name: name.String()}
	con.wg.Go(con.reap)
	return con, nil
}

type console struct {
	master *os.File
	pid    int
	name   string
	log    *slog.Logger

	wg        sync.WaitGroup
	done      chan struct{} // closed when wait4 returned for pid
	closeOnce sync.Once
}

// reap waits for the attached process, which liblxc creates as our child.
// Until wait4 returns the pid cannot be reused, so Close may signal it.
func (c *console) reap() {
	defer close(c.done)
	for {
		var ws unix.WaitStatus
		_, err := unix.Wait4(c.pid, &ws, 0, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		attrs := []any{slog.String("name", c.name), slog.Int("pid", c.pid)}
		switch {
		case err != nil:
			attrs = append(attrs, slog.String("error", err.Error()))
		case ws.Signaled():
			attrs = append(attrs, slog.String("signal", ws.Signal().String()))
		default:
			attrs = append(attrs, slog.Int("exit_code", ws.ExitStatus()))
		}
		c.log.Info("console process exited", attrs...)
		return
	}
}

// Read returns shell output; io.EOF once the shell side is closed.
func (c *console) Read(p []byte) (int, error) {
	n, err := c.master.Read(p)
	if err != nil && (errors.Is(err, syscall.EIO) || errors.Is(err, os.ErrClosed)) {
		return n, io.EOF
	}
	return n, err
}

// Write sends keyboard input.
func (c *console) Write(p []byte) (int, error) { return c.master.Write(p) }

// Resize sets the terminal size; the shell gets SIGWINCH.
func (c *console) Resize(size arilxc.TermSize) error { return setWinsize(c.master, size) }

// Close hangs up the terminal (the shell gets SIGHUP), waits briefly for the
// attached process to exit, kills it if needed and reaps it. Safe to call
// more than once.
func (c *console) Close() error {
	c.closeOnce.Do(func() {
		_ = c.master.Close()
		select {
		case <-c.done:
		case <-time.After(closeGrace):
			if err := unix.Kill(c.pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
				c.log.Warn("console kill failed", slog.String("name", c.name), slog.Int("pid", c.pid),
					slog.String("error", err.Error()))
			}
		}
		c.wg.Wait()
		c.log.Info("console closed", slog.String("name", c.name), slog.Int("pid", c.pid))
	})
	return nil
}

// openPTY allocates a pseudo-terminal pair on the host's /dev/ptmx (used by
// tests; containers use openContainerPTY).
func openPTY() (master, slave *os.File, err error) {
	mfd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open /dev/ptmx: %w", err)
	}
	return ptyFromMaster(mfd)
}

// openContainerPTY allocates a pty in the devpts instance of the container
// whose init process is initPid, by opening dev/pts/ptmx inside its root.
// The container controls that tree, so the path is resolved with
// RESOLVE_IN_ROOT (symlinks cannot leave the container's root, no magic
// links) and the result must be devpts's ptmx device (char 5:2 on a devpts
// filesystem) before it is used.
func openContainerPTY(initPid int) (master, slave *os.File, err error) {
	if initPid <= 0 {
		return nil, nil, errors.New("container has no init process")
	}
	return openPTYIn(fmt.Sprintf("/proc/%d/root", initPid))
}

// openPTYIn opens dev/pts/ptmx below rootDir (see openContainerPTY).
func openPTYIn(rootDir string) (master, slave *os.File, err error) {
	root, err := unix.Open(rootDir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open container root: %w", err)
	}
	defer func() { _ = unix.Close(root) }()
	mfd, err := unix.Openat2(root, "dev/pts/ptmx", &unix.OpenHow{
		Flags:   unix.O_RDWR | unix.O_NOCTTY | unix.O_CLOEXEC | unix.O_NONBLOCK,
		Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("open container /dev/pts/ptmx: %w", err)
	}
	if err := checkPtmx(mfd); err != nil {
		_ = unix.Close(mfd)
		return nil, nil, err
	}
	return ptyFromMaster(mfd)
}

// checkPtmx verifies fd is the ptmx node of a devpts filesystem.
func checkPtmx(fd int) error {
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(fd, &sfs); err != nil {
		return fmt.Errorf("stat ptmx filesystem: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("stat ptmx: %w", err)
	}
	if sfs.Type != unix.DEVPTS_SUPER_MAGIC || st.Mode&unix.S_IFMT != unix.S_IFCHR ||
		unix.Major(st.Rdev) != 5 || unix.Minor(st.Rdev) != 2 {
		return errors.New("container /dev/pts/ptmx is not a devpts ptmx device")
	}
	return nil
}

// ptyFromMaster unlocks the pty and opens its slave through the master
// (TIOCGPTPEER), so no /dev/pts path is looked up. The master stays
// non-blocking so the Go poller manages it and Close interrupts a pending
// Read; the slave (the shell's stdio) is blocking. mfd is consumed.
func ptyFromMaster(mfd int) (master, slave *os.File, err error) {
	if err := unix.IoctlSetPointerInt(mfd, unix.TIOCSPTLCK, 0); err != nil {
		_ = unix.Close(mfd)
		return nil, nil, fmt.Errorf("unlock pty: %w", err)
	}
	sfd, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(mfd), uintptr(unix.TIOCGPTPEER),
		uintptr(unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC))
	if errno != 0 {
		_ = unix.Close(mfd)
		return nil, nil, fmt.Errorf("open pty peer: %w", errno)
	}
	return os.NewFile(uintptr(mfd), "ptmx"), os.NewFile(sfd, "pty"), nil
}

func setWinsize(f *os.File, size arilxc.TermSize) error {
	cols, rows := size.Cols, size.Rows
	if cols == 0 || rows == 0 {
		cols, rows = 80, 24
	}
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ioErr error
	if err := conn.Control(func(fd uintptr) {
		ioErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	}); err != nil {
		return err
	}
	if ioErr != nil {
		return fmt.Errorf("set terminal size: %w", ioErr)
	}
	return nil
}
