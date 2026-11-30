package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/execx"
)

// ErrQuotaBelowUsage means a quota smaller than the space already used was
// requested.
var ErrQuotaBelowUsage = errors.New("quota is below the space already used")

// Volume is a data volume of a container (SPEC §6.3).
type Volume struct {
	Name      string `json:"name"`
	SizeGB    int    `json:"size_gb"` // refquota; 0 = no limit
	UsedBytes uint64 `json:"used_bytes"`
	HostPath  string `json:"-"`
}

// VolumesRoot returns the canmount=off dataset under which volumes live.
func VolumesRoot(pool core.StorageConfig) string { return pool.Dataset + "/volumes" }

// ContainerVolumesDataset returns the canmount=off parent of one container's
// volumes. It survives the container when volumes are kept.
func ContainerVolumesDataset(pool core.StorageConfig, name core.ContainerName) string {
	return VolumesRoot(pool) + "/" + name.String()
}

// VolumeDataset returns the dataset of one volume.
func VolumeDataset(pool core.StorageConfig, name core.ContainerName, vol core.VolumeName) string {
	return ContainerVolumesDataset(pool, name) + "/" + vol.String()
}

// VolumePath returns where a volume is mounted on the host: below the
// configured volumes directory, outside /var/lib/lxc, so deleting the LXC
// container can never reach into a volume.
func (m *Manager) VolumePath(name core.ContainerName, vol core.VolumeName) string {
	return filepath.Join(m.volumesDir, name.String(), vol.String())
}

func quotaValue(gb int) string {
	if gb <= 0 {
		return "none"
	}
	return strconv.Itoa(gb) + "G"
}

func zfsSetSpec(ds string, props ...string) execx.Spec {
	return execx.Spec{Program: execx.Zfs, Args: append(append([]string{"set"}, props...), "--", ds), Timeout: createTimeout}
}

// SetQuota sets the refquota of a container's root filesystem (SPEC §5.4
// disk_gb); 0 removes it.
func (m *Manager) SetQuota(ctx context.Context, poolName string, name core.ContainerName, gb int) error {
	if err := m.CanHostContainers(poolName); err != nil {
		return err
	}
	return m.setQuota(ctx, ContainerDataset(m.pools[poolName], name), gb)
}

func (m *Manager) setQuota(ctx context.Context, ds string, gb int) error {
	if gb < 0 {
		return fmt.Errorf("set quota on %s: negative size", ds)
	}
	if _, err := m.run.Run(ctx, zfsSetSpec(ds, "refquota="+quotaValue(gb))); err != nil {
		var xe *execx.Error
		if errors.As(err, &xe) && strings.Contains(xe.StderrTail, "less than current") {
			return fmt.Errorf("%w: %s", ErrQuotaBelowUsage, ds)
		}
		return fmt.Errorf("set quota on %s: %w", ds, err)
	}
	return nil
}

// VolumeSpec describes a volume to create or adopt.
type VolumeSpec struct {
	Name   core.VolumeName
	SizeGB int // 0 = no limit
}

// CreateVolume creates a volume dataset mounted at VolumePath and hands its
// root directory to uid:gid (the container's root user on the host). A
// volume kept from an earlier container with the same name is adopted
// (data preserved, size updated); adopted reports that.
func (m *Manager) CreateVolume(ctx context.Context, poolName string, name core.ContainerName, v VolumeSpec, uid, gid int) (adopted bool, err error) {
	if err := m.CanHostContainers(poolName); err != nil {
		return false, err
	}
	if name.IsZero() || v.Name.String() == "" {
		return false, fmt.Errorf("%w: empty container or volume name", core.ErrInvalidName)
	}
	if m.volumesDir == "" {
		return false, errors.New("create volume: no volumes directory configured")
	}
	p := m.pools[poolName]
	parent := ContainerVolumesDataset(p, name)
	ok, err := m.exists(ctx, parent)
	if err != nil {
		return false, err
	}
	if !ok {
		if _, err := m.run.Run(ctx, zfsCreateParentsSpec(parent, "canmount=off")); err != nil {
			return false, fmt.Errorf("create %s: %w", parent, err)
		}
	}
	ds := VolumeDataset(p, name, v.Name)
	path := m.VolumePath(name, v.Name)
	if adopted, err = m.exists(ctx, ds); err != nil {
		return false, err
	}
	if adopted {
		if _, err := m.run.Run(ctx, zfsSetSpec(ds, "mountpoint="+path)); err != nil {
			return true, fmt.Errorf("mount kept volume %s: %w", ds, err)
		}
		if err := m.setQuota(ctx, ds, v.SizeGB); err != nil {
			return true, err
		}
	} else {
		spec := zfsCreateSpec(ds, path)
		spec.Args = append([]string{"create", "-o", "refquota=" + quotaValue(v.SizeGB)}, spec.Args[1:]...)
		if _, err := m.run.Run(ctx, spec); err != nil {
			return false, fmt.Errorf("create volume %s: %w", ds, err)
		}
	}
	return adopted, chownDir(path, uid, gid)
}

// chownDir hands the volume root to the container's root user. Only the
// directory itself; files inside a kept volume already belong to it.
func chownDir(path string, uid, gid int) error {
	if uid < 0 || gid < 0 {
		return nil // tests with a fake zfs
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("volume mountpoint: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("volume mountpoint %s is not a directory", path)
	}
	if err := os.Lchown(path, uid, gid); err != nil {
		return fmt.Errorf("chown volume %s: %w", path, err)
	}
	return nil
}

// DestroyVolumes destroys all volumes of a container (and their snapshots).
// Missing volumes are success.
func (m *Manager) DestroyVolumes(ctx context.Context, poolName string, name core.ContainerName) error {
	if err := m.CanHostContainers(poolName); err != nil {
		return err
	}
	if name.IsZero() {
		return fmt.Errorf("%w: empty container name", core.ErrInvalidName)
	}
	p := m.pools[poolName]
	ds := ContainerVolumesDataset(p, name)
	// Defence in depth: only ever destroy <pool>/volumes/<valid name>.
	if !strings.HasPrefix(ds, VolumesRoot(p)+"/") || strings.Contains(ds[len(VolumesRoot(p))+1:], "/") {
		return fmt.Errorf("refusing to destroy %q", ds)
	}
	ok, err := m.exists(ctx, ds)
	if err != nil || !ok {
		return err
	}
	if _, err := m.run.Run(ctx, zfsDestroySpec(ds)); err != nil {
		return fmt.Errorf("destroy volumes %s: %w", ds, err)
	}
	return nil
}

// DestroyVolume destroys one volume (and its snapshots); missing is success.
// Used to undo a failed create without touching volumes kept from before.
func (m *Manager) DestroyVolume(ctx context.Context, poolName string, name core.ContainerName, vol core.VolumeName) error {
	if err := m.CanHostContainers(poolName); err != nil {
		return err
	}
	if name.IsZero() || vol.String() == "" {
		return fmt.Errorf("%w: empty container or volume name", core.ErrInvalidName)
	}
	ds := VolumeDataset(m.pools[poolName], name, vol)
	ok, err := m.exists(ctx, ds)
	if err != nil || !ok {
		return err
	}
	if _, err := m.run.Run(ctx, zfsDestroySpec(ds)); err != nil {
		return fmt.Errorf("destroy volume %s: %w", ds, err)
	}
	return nil
}

// Volumes lists a container's volumes, sorted by name.
func (m *Manager) Volumes(ctx context.Context, poolName string, name core.ContainerName) ([]Volume, error) {
	if err := m.CanHostContainers(poolName); err != nil {
		return nil, err
	}
	parent := ContainerVolumesDataset(m.pools[poolName], name)
	ok, err := m.exists(ctx, parent)
	if err != nil || !ok {
		return []Volume{}, err
	}
	rows, err := m.list(ctx, execx.Spec{Program: execx.Zfs,
		Args: []string{"list", "-H", "-p", "-r", "-d", "1", "-s", "name", "-o", "name,refquota,used,mountpoint", "--", parent}})
	if err != nil {
		return nil, err
	}
	out := []Volume{}
	for _, r := range rows {
		if len(r) != 4 || r[0] == parent {
			continue
		}
		used, _ := strconv.ParseUint(r[2], 10, 64)
		out = append(out, Volume{Name: strings.TrimPrefix(r[0], parent+"/"), SizeGB: bytesToGB(r[1]), UsedBytes: used, HostPath: r[3]})
	}
	return out, nil
}

// bytesToGB converts a parsable refquota ("0", "none", "-" or bytes) to GiB.
func bytesToGB(v string) int {
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		return 0
	}
	return int(n >> 30)
}

// list runs a zfs list with -H and returns its tab-separated rows.
func (m *Manager) list(ctx context.Context, spec execx.Spec) ([][]string, error) {
	out, err := m.run.Run(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("zfs %s: %w", spec.Args[0], err)
	}
	var rows [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(out.Stdout)), "\n") {
		if line != "" {
			rows = append(rows, strings.Split(line, "\t"))
		}
	}
	return rows, nil
}

// DiskUsed returns the space used by a container's root filesystem.
func (m *Manager) DiskUsed(ctx context.Context, poolName string, name core.ContainerName) (uint64, error) {
	if err := m.CanHostContainers(poolName); err != nil {
		return 0, err
	}
	ds := ContainerDataset(m.pools[poolName], name)
	rows, err := m.list(ctx, execx.Spec{Program: execx.Zfs, Args: []string{"list", "-H", "-p", "-o", "used", "--", ds}})
	if err != nil {
		return 0, err
	}
	if len(rows) != 1 || len(rows[0]) != 1 {
		return 0, fmt.Errorf("zfs list %s: unexpected output", ds)
	}
	return strconv.ParseUint(rows[0][0], 10, 64)
}
