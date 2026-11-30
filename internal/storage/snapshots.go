package storage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/execx"
)

// Snapshot errors.
var (
	// ErrSnapshotNotFound means the container has no snapshot of that name.
	ErrSnapshotNotFound = errors.New("snapshot not found")
	// ErrSnapshotExists means a snapshot of that name already exists.
	ErrSnapshotExists = errors.New("snapshot already exists")
)

// NotLatestError is returned by Rollback when newer snapshots exist and
// discarding them was not requested (ZFS can only roll back to the most
// recent snapshot without destroying the newer ones).
type NotLatestError struct {
	Snapshot string
	Newer    []string // snapshots that a rollback would destroy, oldest first
}

func (e *NotLatestError) Error() string {
	return fmt.Sprintf("snapshot %s is not the latest; restoring it destroys %s", e.Snapshot, strings.Join(e.Newer, ", "))
}

// Snapshot describes a container snapshot (SPEC §7.4).
type Snapshot struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UsedBytes uint64    `json:"used_bytes"` // space held only by this rootfs snapshot
	Volumes   []string  `json:"volumes"`    // volumes snapshotted together with the rootfs
	txg       uint64
}

const snapshotTimeout = 2 * time.Minute

// containerSnapshots lists the rootfs snapshots of a container, oldest first.
func (m *Manager) containerSnapshots(ctx context.Context, p core.StorageConfig, name core.ContainerName) ([]Snapshot, error) {
	ds := ContainerDataset(p, name)
	rows, err := m.list(ctx, execx.Spec{Program: execx.Zfs, Args: []string{
		"list", "-H", "-p", "-t", "snapshot", "-d", "1", "-s", "createtxg", "-o", "name,createtxg,creation,used", "--", ds}})
	if err != nil {
		return nil, err
	}
	out := []Snapshot{}
	for _, r := range rows {
		if len(r) != 4 {
			continue
		}
		dsName, snap, ok := strings.Cut(r[0], "@")
		if !ok || dsName != ds {
			continue
		}
		txg, _ := strconv.ParseUint(r[1], 10, 64)
		secs, _ := strconv.ParseInt(r[2], 10, 64)
		used, _ := strconv.ParseUint(r[3], 10, 64)
		out = append(out, Snapshot{Name: snap, CreatedAt: time.Unix(secs, 0).UTC(), UsedBytes: used, Volumes: []string{}, txg: txg})
	}
	return out, nil
}

// volumeSnapshots maps snapshot name -> volumes that have it.
func (m *Manager) volumeSnapshots(ctx context.Context, p core.StorageConfig, name core.ContainerName) (map[string][]string, error) {
	parent := ContainerVolumesDataset(p, name)
	ok, err := m.exists(ctx, parent)
	if err != nil || !ok {
		return map[string][]string{}, err
	}
	rows, err := m.list(ctx, execx.Spec{Program: execx.Zfs, Args: []string{
		"list", "-H", "-t", "snapshot", "-r", "-o", "name", "--", parent}})
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range rows {
		dsName, snap, ok := strings.Cut(r[0], "@")
		vol, isVol := strings.CutPrefix(dsName, parent+"/")
		if ok && isVol && !strings.Contains(vol, "/") {
			out[snap] = append(out[snap], vol)
		}
	}
	for k := range out {
		slices.Sort(out[k])
	}
	return out, nil
}

// Snapshots lists a container's snapshots, oldest first.
func (m *Manager) Snapshots(ctx context.Context, poolName string, name core.ContainerName) ([]Snapshot, error) {
	if err := m.CanHostContainers(poolName); err != nil {
		return nil, err
	}
	p := m.pools[poolName]
	snaps, err := m.containerSnapshots(ctx, p, name)
	if err != nil {
		return nil, err
	}
	vols, err := m.volumeSnapshots(ctx, p, name)
	if err != nil {
		return nil, err
	}
	for i := range snaps {
		if v := vols[snaps[i].Name]; v != nil {
			snaps[i].Volumes = v
		}
	}
	return snaps, nil
}

// CreateSnapshot snapshots the container's rootfs and, with includeVolumes,
// all its volumes in one atomic zfs command (one point in time).
func (m *Manager) CreateSnapshot(ctx context.Context, poolName string, name core.ContainerName, snap core.SnapshotName, includeVolumes bool) error {
	if err := m.CanHostContainers(poolName); err != nil {
		return err
	}
	p := m.pools[poolName]
	targets := []string{ContainerDataset(p, name) + "@" + snap.String()}
	if includeVolumes {
		vols, err := m.Volumes(ctx, poolName, name)
		if err != nil {
			return err
		}
		for _, v := range vols {
			targets = append(targets, ContainerVolumesDataset(p, name)+"/"+v.Name+"@"+snap.String())
		}
	}
	args := append([]string{"snapshot", "--"}, targets...)
	if _, err := m.run.Run(ctx, execx.Spec{Program: execx.Zfs, Args: args, Timeout: snapshotTimeout}); err != nil {
		var xe *execx.Error
		if errors.As(err, &xe) && strings.Contains(xe.StderrTail, "already exists") {
			return fmt.Errorf("%w: %s", ErrSnapshotExists, snap)
		}
		return fmt.Errorf("snapshot %s@%s: %w", name, snap, err)
	}
	return nil
}

// find returns the index of snap in snaps, or -1.
func find(snaps []Snapshot, snap core.SnapshotName) int {
	return slices.IndexFunc(snaps, func(s Snapshot) bool { return s.Name == snap.String() })
}

// DeleteSnapshot destroys the snapshot on the rootfs and on every volume
// that has it.
func (m *Manager) DeleteSnapshot(ctx context.Context, poolName string, name core.ContainerName, snap core.SnapshotName) error {
	all, err := m.Snapshots(ctx, poolName, name)
	if err != nil {
		return err
	}
	i := find(all, snap)
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrSnapshotNotFound, snap)
	}
	p := m.pools[poolName]
	for _, ds := range snapshotDatasets(p, name, all[i]) {
		if _, err := m.run.Run(ctx, execx.Spec{Program: execx.Zfs,
			Args: []string{"destroy", "--", ds + "@" + snap.String()}, Timeout: destroyTimeout}); err != nil {
			return fmt.Errorf("destroy snapshot %s@%s: %w", ds, snap, err)
		}
	}
	return nil
}

func snapshotDatasets(p core.StorageConfig, name core.ContainerName, s Snapshot) []string {
	out := []string{ContainerDataset(p, name)}
	for _, v := range s.Volumes {
		out = append(out, ContainerVolumesDataset(p, name)+"/"+v)
	}
	return out
}

// NewerSnapshots returns the snapshots taken after snap, oldest first.
func (m *Manager) NewerSnapshots(ctx context.Context, poolName string, name core.ContainerName, snap core.SnapshotName) ([]string, error) {
	all, err := m.Snapshots(ctx, poolName, name)
	if err != nil {
		return nil, err
	}
	i := find(all, snap)
	if i < 0 {
		return nil, fmt.Errorf("%w: %s", ErrSnapshotNotFound, snap)
	}
	newer := []string{}
	for _, s := range all[i+1:] {
		newer = append(newer, s.Name)
	}
	return newer, nil
}

// Rollback returns the rootfs, and every volume that has the snapshot, to
// snap. If newer snapshots exist it fails with *NotLatestError unless
// discardNewer is set; then ZFS destroys them (zfs rollback -r). The
// container must be stopped (the caller's job ensures that).
func (m *Manager) Rollback(ctx context.Context, poolName string, name core.ContainerName, snap core.SnapshotName, discardNewer bool) error {
	all, err := m.Snapshots(ctx, poolName, name)
	if err != nil {
		return err
	}
	i := find(all, snap)
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrSnapshotNotFound, snap)
	}
	if newer := all[i+1:]; len(newer) > 0 && !discardNewer {
		names := make([]string, len(newer))
		for j, s := range newer {
			names[j] = s.Name
		}
		return &NotLatestError{Snapshot: snap.String(), Newer: names}
	}
	p := m.pools[poolName]
	for _, ds := range snapshotDatasets(p, name, all[i]) {
		args := []string{"rollback"}
		if discardNewer {
			args = append(args, "-r")
		}
		args = append(args, "--", ds+"@"+snap.String())
		if _, err := m.run.Run(ctx, execx.Spec{Program: execx.Zfs, Args: args, Timeout: destroyTimeout}); err != nil {
			return fmt.Errorf("roll back %s to %s: %w", ds, snap, err)
		}
	}
	return nil
}
