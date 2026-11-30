// Package hostinfo reads static facts about the host (hostname, OS, kernel,
// uptime, CPU and memory totals) from /proc and /etc. It runs no external
// programs.
package hostinfo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// ErrParse means a host file had an unexpected format.
var ErrParse = errors.New("unexpected host file format")

// Info is a snapshot of host facts.
type Info struct {
	Hostname         string
	OS               string // PRETTY_NAME from os-release, e.g. "Debian GNU/Linux 13 (trixie)"
	Kernel           string // kernel release, e.g. "6.12.48+deb13-amd64"
	UptimeSeconds    int64
	CPUCores         int
	MemoryTotalBytes uint64
}

// Reader reads host facts from a filesystem rooted at the host's "/".
type Reader struct {
	fsys   fs.FS
	numCPU func() int
}

// NewReader returns a Reader for the real host.
func NewReader() *Reader {
	return &Reader{fsys: os.DirFS("/"), numCPU: runtime.NumCPU}
}

// NewReaderFS returns a Reader over fsys (paths without a leading slash, e.g.
// "proc/uptime"), reporting numCPU cores. Intended for tests.
func NewReaderFS(fsys fs.FS, numCPU int) *Reader {
	return &Reader{fsys: fsys, numCPU: func() int { return numCPU }}
}

// Read collects the host facts.
func (r *Reader) Read(ctx context.Context) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	var info Info
	var err error

	if info.Hostname, err = r.readTrimmed("proc/sys/kernel/hostname"); err != nil {
		return Info{}, err
	}
	if info.Kernel, err = r.readTrimmed("proc/sys/kernel/osrelease"); err != nil {
		return Info{}, err
	}
	if info.UptimeSeconds, err = r.uptime(); err != nil {
		return Info{}, err
	}
	if info.MemoryTotalBytes, err = r.memTotal(); err != nil {
		return Info{}, err
	}
	info.OS = r.osName()
	info.CPUCores = r.numCPU()
	return info, nil
}

func (r *Reader) readTrimmed(name string) (string, error) {
	b, err := fs.ReadFile(r.fsys, name)
	if err != nil {
		return "", fmt.Errorf("read /%s: %w", name, err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return "", fmt.Errorf("%w: /%s is empty", ErrParse, name)
	}
	return s, nil
}

// uptime parses the first field of /proc/uptime ("12345.67 98765.43").
func (r *Reader) uptime() (int64, error) {
	s, err := r.readTrimmed("proc/uptime")
	if err != nil {
		return 0, err
	}
	first, _, _ := strings.Cut(s, " ")
	f, err := strconv.ParseFloat(first, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("%w: /proc/uptime %q", ErrParse, first)
	}
	return int64(f), nil
}

// memTotal parses the "MemTotal: N kB" line of /proc/meminfo.
func (r *Reader) memTotal() (uint64, error) {
	b, err := fs.ReadFile(r.fsys, "proc/meminfo")
	if err != nil {
		return 0, fmt.Errorf("read /proc/meminfo: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, fmt.Errorf("%w: MemTotal line %q", ErrParse, sc.Text())
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: MemTotal value %q", ErrParse, fields[0])
		}
		return kb * 1024, nil
	}
	return 0, fmt.Errorf("%w: no MemTotal in /proc/meminfo", ErrParse)
}

// osName returns PRETTY_NAME from os-release (etc, then usr/lib), or "Linux".
func (r *Reader) osName() string {
	for _, name := range []string{"etc/os-release", "usr/lib/os-release"} {
		b, err := fs.ReadFile(r.fsys, name)
		if err != nil {
			continue
		}
		if v := osReleaseValue(b, "PRETTY_NAME"); v != "" {
			return v
		}
	}
	return "Linux"
}

// osReleaseValue extracts KEY=value from os-release content, removing quotes.
func osReleaseValue(b []byte, key string) string {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), key+"=")
		if !ok {
			continue
		}
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		return v
	}
	return ""
}
