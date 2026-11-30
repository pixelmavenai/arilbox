// Package storage manages storage pools (SPEC §6): per-container root
// filesystem datasets, data volumes, quotas and snapshots on ZFS pools.
package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/execx"
)

// Errors returned by the Manager.
var (
	// ErrPoolNotFound means no pool with that name is configured.
	ErrPoolNotFound = errors.New("storage pool not found")
	// ErrDatasetExists means the container dataset already exists.
	ErrDatasetExists = errors.New("container dataset already exists")
	// ErrNotImplemented means the pool type can't host containers yet.
	ErrNotImplemented = errors.New("not implemented yet")
	// ErrZpoolMissing means the ZFS pool of a configured dataset is not imported.
	ErrZpoolMissing = errors.New("zfs pool not available")
)

const (
	createTimeout  = 30 * time.Second
	destroyTimeout = 5 * time.Minute
)

// Manager operates on the configured pools. All dataset names it touches are
// built from a configured pool dataset plus validated container names.
type Manager struct {
	run        execx.Runner
	pools      map[string]core.StorageConfig
	volumesDir string // host directory below which volumes are mounted
}

// Option configures a Manager.
type Option func(*Manager)

// WithVolumesDir sets the host directory below which volumes are mounted
// (<data_dir>/volumes). Without it, volumes cannot be created.
func WithVolumesDir(dir string) Option {
	return func(m *Manager) { m.volumesDir = filepath.Clean(dir) }
}

// New returns a Manager for pools.
func New(run execx.Runner, pools []core.StorageConfig, opts ...Option) *Manager {
	m := &Manager{run: run, pools: make(map[string]core.StorageConfig, len(pools))}
	for _, p := range pools {
		m.pools[p.Name] = p
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

// Pool returns the named pool's configuration.
func (m *Manager) Pool(name string) (core.StorageConfig, error) {
	p, ok := m.pools[name]
	if !ok {
		return core.StorageConfig{}, fmt.Errorf("%w: %q", ErrPoolNotFound, name)
	}
	return p, nil
}

// CanHostContainers reports whether containers can be created on the pool in
// this version (ZFS only; dir pools come later).
func (m *Manager) CanHostContainers(name string) error {
	p, err := m.Pool(name)
	if err != nil {
		return err
	}
	if p.Type != core.StorageZFS {
		return fmt.Errorf("%w: containers on %s pools", ErrNotImplemented, p.Type)
	}
	return nil
}

// ContainersRoot returns the dataset under which container datasets live.
func ContainersRoot(pool core.StorageConfig) string { return pool.Dataset + "/containers" }

// ContainerDataset returns the dataset of one container's root filesystem.
func ContainerDataset(pool core.StorageConfig, name core.ContainerName) string {
	return ContainersRoot(pool) + "/" + name.String()
}

// zfsListSpec checks whether a dataset exists.
func zfsListSpec(ds string) execx.Spec {
	return execx.Spec{Program: execx.Zfs, Args: []string{"list", "-H", "-o", "name", "--", ds}}
}

// zfsCreateParentsSpec creates a dataset and missing parents (pool roots only).
func zfsCreateParentsSpec(ds string, props ...string) execx.Spec {
	args := []string{"create", "-p"}
	for _, p := range props {
		args = append(args, "-o", p)
	}
	return execx.Spec{Program: execx.Zfs, Args: append(args, "--", ds), Timeout: createTimeout}
}

// zfsCreateSpec creates one container dataset mounted at mountpoint.
func zfsCreateSpec(ds, mountpoint string) execx.Spec {
	return execx.Spec{
		Program: execx.Zfs,
		Args:    []string{"create", "-o", "mountpoint=" + mountpoint, "--", ds},
		Timeout: createTimeout,
	}
}

// zfsDestroySpec destroys one container dataset and its snapshots.
func zfsDestroySpec(ds string) execx.Spec {
	return execx.Spec{Program: execx.Zfs, Args: []string{"destroy", "-r", "--", ds}, Timeout: destroyTimeout}
}

// exists reports whether a dataset exists. "does not exist" is false, nil.
func (m *Manager) exists(ctx context.Context, ds string) (bool, error) {
	_, err := m.run.Run(ctx, zfsListSpec(ds))
	if err == nil {
		return true, nil
	}
	var xe *execx.Error
	if errors.As(err, &xe) && strings.Contains(xe.StderrTail, "does not exist") {
		return false, nil
	}
	return false, fmt.Errorf("check dataset %s: %w", ds, err)
}

// EnsureRoots prepares every pool: dir pools get their directory; ZFS pools
// get their root dataset, <root>/containers and <root>/volumes (both
// canmount=off) if missing.
// It never creates or imports a zpool.
func (m *Manager) EnsureRoots(ctx context.Context) error {
	for _, p := range m.pools {
		switch p.Type {
		case core.StorageDir:
			if err := os.MkdirAll(p.Path, 0o711); err != nil {
				return fmt.Errorf("pool %s: %w", p.Name, err)
			}
		case core.StorageZFS:
			zpool, _, _ := strings.Cut(p.Dataset, "/")
			ok, err := m.exists(ctx, zpool)
			if err != nil {
				return fmt.Errorf("pool %s: %w", p.Name, err)
			}
			if !ok {
				return fmt.Errorf("pool %s: %w: %q is not imported", p.Name, ErrZpoolMissing, zpool)
			}
			for _, step := range []struct {
				ds    string
				props []string
			}{{p.Dataset, nil}, {ContainersRoot(p), []string{"canmount=off"}}, {VolumesRoot(p), []string{"canmount=off"}}} {
				ok, err := m.exists(ctx, step.ds)
				if err != nil {
					return fmt.Errorf("pool %s: %w", p.Name, err)
				}
				if ok {
					continue
				}
				if _, err := m.run.Run(ctx, zfsCreateParentsSpec(step.ds, step.props...)); err != nil {
					return fmt.Errorf("pool %s: create %s: %w", p.Name, step.ds, err)
				}
			}
		}
	}
	return nil
}

// CreateContainerFS creates the container's dataset, mounted at mountpoint
// (the backend's rootfs directory). It fails with ErrDatasetExists rather
// than reuse an existing dataset.
func (m *Manager) CreateContainerFS(ctx context.Context, poolName string, name core.ContainerName, mountpoint string) error {
	if err := m.CanHostContainers(poolName); err != nil {
		return err
	}
	if name.IsZero() {
		return fmt.Errorf("%w: empty container name", core.ErrInvalidName)
	}
	if !filepath.IsAbs(mountpoint) || filepath.Clean(mountpoint) != mountpoint || strings.ContainsAny(mountpoint, " \n\r\x00,") {
		return fmt.Errorf("create container dataset: bad mountpoint %q", mountpoint)
	}
	p := m.pools[poolName]
	ds := ContainerDataset(p, name)
	ok, err := m.exists(ctx, ds)
	if err != nil {
		return err
	}
	if ok {
		return fmt.Errorf("%w: %s", ErrDatasetExists, ds)
	}
	if _, err := m.run.Run(ctx, zfsCreateSpec(ds, mountpoint)); err != nil {
		return fmt.Errorf("create dataset %s: %w", ds, err)
	}
	return nil
}

// DestroyContainerFS destroys the container's dataset (and its snapshots).
// A missing dataset is success.
func (m *Manager) DestroyContainerFS(ctx context.Context, poolName string, name core.ContainerName) error {
	if err := m.CanHostContainers(poolName); err != nil {
		return err
	}
	if name.IsZero() {
		return fmt.Errorf("%w: empty container name", core.ErrInvalidName)
	}
	p := m.pools[poolName]
	ds := ContainerDataset(p, name)
	// Defence in depth: only ever destroy <pool>/containers/<valid name>.
	if !strings.HasPrefix(ds, ContainersRoot(p)+"/") || strings.Count(ds[len(ContainersRoot(p))+1:], "/") != 0 {
		return fmt.Errorf("refusing to destroy %q", ds)
	}
	ok, err := m.exists(ctx, ds)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if _, err := m.run.Run(ctx, zfsDestroySpec(ds)); err != nil {
		return fmt.Errorf("destroy dataset %s: %w", ds, err)
	}
	return nil
}

// ContainerFSExists reports whether the container's dataset exists.
func (m *Manager) ContainerFSExists(ctx context.Context, poolName string, name core.ContainerName) (bool, error) {
	if err := m.CanHostContainers(poolName); err != nil {
		return false, err
	}
	return m.exists(ctx, ContainerDataset(m.pools[poolName], name))
}

// PoolUsage is the space used and available in a pool.
type PoolUsage struct {
	Name           string `json:"name"`
	Type           string `json:"type"`
	UsedBytes      uint64 `json:"used_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
}

// Usage reports every pool's space, sorted by name. A dir pool reports its
// filesystem.
func (m *Manager) Usage(ctx context.Context) ([]PoolUsage, error) {
	names := make([]string, 0, len(m.pools))
	for n := range m.pools {
		names = append(names, n)
	}
	slices.Sort(names)
	out := make([]PoolUsage, 0, len(names))
	for _, n := range names {
		p := m.pools[n]
		u := PoolUsage{Name: p.Name, Type: string(p.Type)}
		switch p.Type {
		case core.StorageZFS:
			rows, err := m.list(ctx, execx.Spec{Program: execx.Zfs, Args: []string{"list", "-H", "-p", "-o", "used,avail", "--", p.Dataset}})
			if err != nil {
				return nil, err
			}
			if len(rows) != 1 || len(rows[0]) != 2 {
				return nil, fmt.Errorf("zfs list %s: unexpected output", p.Dataset)
			}
			u.UsedBytes, _ = strconv.ParseUint(rows[0][0], 10, 64)
			u.AvailableBytes, _ = strconv.ParseUint(rows[0][1], 10, 64)
		case core.StorageDir:
			var st unix.Statfs_t
			if err := unix.Statfs(p.Path, &st); err != nil {
				return nil, fmt.Errorf("pool %s: %w", p.Name, err)
			}
			bs := uint64(st.Bsize)
			u.UsedBytes = (st.Blocks - st.Bfree) * bs
			u.AvailableBytes = st.Bavail * bs
		}
		out = append(out, u)
	}
	return out, nil
}
