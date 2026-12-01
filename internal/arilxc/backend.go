// Package arilxc defines the ContainerBackend interface, its types and errors,
// and an in-memory Mock for tests. It is pure Go; the go-lxc implementation
// lives in the lxcgo subpackage (SPEC §5.1).
package arilxc

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/pixelmavenai/arilbox/internal/core"
)

// ContainerBackend manages system containers. All container operations in the
// daemon go through this interface. Implementations must be safe for
// concurrent use across different containers; callers serialize operations on
// the same container (SPEC §8).
type ContainerBackend interface {
	List(ctx context.Context) ([]ContainerInfo, error)
	Info(ctx context.Context, name core.ContainerName) (ContainerInfo, error)
	// Create defines the container and fills its rootfs from the template.
	// On failure a partial definition may remain; the caller removes it
	// (storage first, then Destroy).
	Create(ctx context.Context, spec CreateSpec) error
	Start(ctx context.Context, name core.ContainerName) error
	Stop(ctx context.Context, name core.ContainerName, timeout time.Duration) error
	Kill(ctx context.Context, name core.ContainerName) error
	Destroy(ctx context.Context, name core.ContainerName) error
	// SetLimits applies limits to a running container's cgroup at once and
	// saves them in its config for the next start. Disk quotas are not
	// part of it: the root filesystem belongs to storage (SPEC §6.2).
	SetLimits(ctx context.Context, name core.ContainerName, limits Limits) error
	// SetAutostart sets whether the container starts with the host.
	SetAutostart(ctx context.Context, name core.ContainerName, autostart bool) error
	// Exec runs cmd (no shell) as root in a running container, feeding it
	// stdin (nil: /dev/null; at most MaxExecStdin bytes), and returns its
	// bounded output and exit code.
	Exec(ctx context.Context, name core.ContainerName, cmd []string, stdin []byte) (ExecOutput, error)
	// DistroConfig returns the distro config lines of a defined container
	// (see CreateSpec.Prepared).
	DistroConfig(ctx context.Context, name core.ContainerName) (DistroConfig, error)
	// Console starts an interactive login shell as root in a running
	// container on a new pseudo-terminal of the given size. Closing the
	// Console ends the shell. A stopped container is ErrWrongState.
	Console(ctx context.Context, name core.ContainerName, size TermSize) (Console, error)
}

// TermSize is a terminal size in character cells.
type TermSize struct {
	Cols, Rows uint16
}

// Console is an interactive terminal session: Read returns terminal output,
// Write sends keyboard input. Read returns io.EOF once the shell has exited.
type Console interface {
	io.ReadWriteCloser
	Resize(size TermSize) error
}

// Errors returned by ContainerBackend implementations. Wrap them with %w.
var (
	// ErrNotFound means the container does not exist.
	ErrNotFound = errors.New("container not found")
	// ErrExists means a container with that name already exists.
	ErrExists = errors.New("container already exists")
	// ErrWrongState means the operation is not allowed in the container's current state.
	ErrWrongState = errors.New("container in wrong state")
	// ErrNoNetwork means the container started but got no IPv4 address in time.
	ErrNoNetwork = errors.New("container has no IPv4 address")
	// ErrTemplateDownload means fetching the template image failed.
	ErrTemplateDownload = errors.New("template download failed")
	// ErrUnsupported means the backend does not implement the operation (yet).
	ErrUnsupported = errors.New("operation not supported by this backend")
)

// State is the lifecycle state of a container.
type State string

// Container states (SPEC §5.1).
const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateFrozen   State = "frozen"
	StateError    State = "error"
)

// ContainerInfo describes a container as reported by the backend.
type ContainerInfo struct {
	Name        string    `json:"name"`
	State       State     `json:"state"`
	IPv4        []string  `json:"ipv4"`
	IPv6        []string  `json:"ipv6"`
	PID         int       `json:"pid"`
	CPUUsageNs  uint64    `json:"cpu_usage_ns"`
	MemoryBytes uint64    `json:"memory_bytes"`
	CreatedAt   time.Time `json:"created_at"`
	Template    string    `json:"template"`
	GPU         bool      `json:"gpu"`
	AppID       string    `json:"app_id,omitempty"`
}

// Template selects the distribution image a container is created from.
type Template struct {
	Distro  string
	Release string
}

// String returns "distro/release".
func (t Template) String() string { return t.Distro + "/" + t.Release }

// ImageRelease returns the release name the LXC image server
// (images.linuxcontainers.org, used by the "download" template) knows the
// release by: Debian and Ubuntu are listed by codename, not version.
func (t Template) ImageRelease() string {
	switch t {
	case Template{Distro: "debian", Release: "13"}:
		return "trixie"
	case Template{Distro: "ubuntu", Release: "24.04"}:
		return "noble"
	}
	return t.Release
}

// Network describes how a container attaches to the host network.
type Network struct {
	Bridge string
	Mode   string // "dhcp" in v1
}

// Limits are the resource limits of a container (SPEC §5.4). Zero means
// "unlimited" except where noted.
type Limits struct {
	Cores    int // CPU cores, enforced via cpu.max
	MemoryMB int // memory.max
	SwapMB   int // memory.swap.max (0 = no swap)
	DiskGB   int // ZFS refquota; not enforced on dir pools
	PidsMax  int // pids.max; 0 means the default (4096)
}

// CreateSpec is a validated request to create a container. Volumes are handled
// by the storage layer, not the container backend.
type CreateSpec struct {
	Name      core.ContainerName
	Template  Template
	Storage   string
	Limits    Limits
	Network   Network
	GPU       bool
	GPUs      []int // indices for NVIDIA_VISIBLE_DEVICES; empty means all
	Nesting   bool
	Autostart bool
	Mounts    []Mount // data volumes, already created by storage
	// Prepared, when set, means the root filesystem is already populated
	// (a clone of a template, SPEC §5.5): nothing is downloaded and
	// Template is not used; the distro config lines are written instead.
	Prepared *DistroConfig
}

// DistroConfig is the distribution part of a container's LXC config that
// the download template writes: its lxc.include lines and lxc.arch. It is
// read from a template's builder and replayed for containers cloned from it.
type DistroConfig struct {
	Includes []string `json:"includes"` // each must pass CheckIncludes
	Arch     string   `json:"arch"`
}

// MaxExecStdin bounds the stdin given to Exec.
const MaxExecStdin = 1 << 20

// ExecOutput is the result of running a command inside a container.
type ExecOutput struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}
