package netx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// DnsmasqUser is the account dnsmasq drops privileges to (created by the
// Debian dnsmasq-base package).
const DnsmasqUser = "dnsmasq"

// leaseDirMode lets dnsmasq read and write its directory; others get nothing.
const leaseDirMode fs.FileMode = 0o750

// prepareLeaseDir creates the dnsmasq directory owned by DnsmasqUser so
// dnsmasq can (re)write its lease file after dropping privileges. An
// existing lease file is handed over too. The parent (data_dir) must be
// traversable by that user; the daemon creates it with mode 0711.
func prepareLeaseDir(leaseFile string) error {
	u, err := user.Lookup(DnsmasqUser)
	if err != nil {
		return fmt.Errorf("look up user %s (is dnsmasq-base installed?): %w", DnsmasqUser, err)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err := errors.Join(err1, err2); err != nil {
		return fmt.Errorf("user %s: bad uid/gid: %w", DnsmasqUser, err)
	}
	return ensureOwned(leaseFile, uid, gid)
}

// ensureOwned creates filepath.Dir(leaseFile) if needed and sets its owner
// and mode, then chowns leaseFile if it exists. Symlinks are refused at both
// paths so a planted link cannot redirect the chown.
func ensureOwned(leaseFile string, uid, gid int) error {
	dir := filepath.Dir(leaseFile)
	if err := os.MkdirAll(dir, leaseDirMode); err != nil {
		return fmt.Errorf("create dnsmasq dir: %w", err)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("dnsmasq dir: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("dnsmasq dir %s is not a directory", dir)
	}
	if err := chownIfNeeded(dir, st, uid, gid); err != nil {
		return err
	}
	if st.Mode().Perm() != leaseDirMode {
		if err := os.Chmod(dir, leaseDirMode); err != nil {
			return fmt.Errorf("chmod dnsmasq dir: %w", err)
		}
	}

	st, err = os.Lstat(leaseFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("lease file: %w", err)
	case !st.Mode().IsRegular():
		return fmt.Errorf("lease file %s is not a regular file", leaseFile)
	}
	return chownIfNeeded(leaseFile, st, uid, gid)
}

func chownIfNeeded(path string, st fs.FileInfo, uid, gid int) error {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) == uid && int(sys.Gid) == gid {
		return nil
	}
	if err := os.Lchown(path, uid, gid); err != nil {
		return fmt.Errorf("chown %s to %s: %w", path, DnsmasqUser, err)
	}
	return nil
}
