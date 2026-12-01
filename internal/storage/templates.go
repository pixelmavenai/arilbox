package storage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/execx"
)

// ErrTemplateNotFound means a template snapshot does not exist.
var ErrTemplateNotFound = errors.New("template not found")

// Templates are prepared root filesystems (e.g. the app-runner image, SPEC
// §5.5): a dataset <pool>/templates/<name>, filled by a builder container,
// then sealed with a snapshot <name>@<version> and unmounted. Containers are
// ZFS clones of that snapshot. A template with clones cannot be destroyed.

// TemplatesRoot returns the dataset under which templates live.
func TemplatesRoot(pool core.StorageConfig) string { return pool.Dataset + "/templates" }

// TemplateDataset returns the dataset of one template.
func TemplateDataset(pool core.StorageConfig, tpl core.ContainerName) string {
	return TemplatesRoot(pool) + "/" + tpl.String()
}

func checkMountpoint(mountpoint string) error {
	if !filepath.IsAbs(mountpoint) || filepath.Clean(mountpoint) != mountpoint || strings.ContainsAny(mountpoint, " \n\r\x00,") {
		return fmt.Errorf("bad mountpoint %q", mountpoint)
	}
	return nil
}

// zfsPool returns the pool if it can host containers.
func (m *Manager) zfsPool(poolName string) (core.StorageConfig, error) {
	if err := m.CanHostContainers(poolName); err != nil {
		return core.StorageConfig{}, err
	}
	return m.pools[poolName], nil
}

// CreateTemplateFS creates an empty template dataset mounted at mountpoint
// (the builder container's rootfs). An existing dataset is ErrDatasetExists.
func (m *Manager) CreateTemplateFS(ctx context.Context, poolName string, tpl core.ContainerName, mountpoint string) error {
	p, err := m.zfsPool(poolName)
	if err != nil {
		return err
	}
	if tpl.IsZero() {
		return fmt.Errorf("%w: empty template name", core.ErrInvalidName)
	}
	if err := checkMountpoint(mountpoint); err != nil {
		return fmt.Errorf("create template dataset: %w", err)
	}
	ds := TemplateDataset(p, tpl)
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

// SealTemplate snapshots the template as version and unmounts it
// (mountpoint=none), so the builder container can be removed while the
// template stays.
func (m *Manager) SealTemplate(ctx context.Context, poolName string, tpl core.ContainerName, version core.SnapshotName) error {
	p, err := m.zfsPool(poolName)
	if err != nil {
		return err
	}
	ds := TemplateDataset(p, tpl)
	if _, err := m.run.Run(ctx, execx.Spec{Program: execx.Zfs, Args: []string{"snapshot", "--", ds + "@" + version.String()}, Timeout: createTimeout}); err != nil {
		return fmt.Errorf("snapshot template %s: %w", ds, err)
	}
	if _, err := m.run.Run(ctx, execx.Spec{Program: execx.Zfs, Args: []string{"set", "mountpoint=none", "--", ds}, Timeout: createTimeout}); err != nil {
		return fmt.Errorf("unmount template %s: %w", ds, err)
	}
	return nil
}

// TemplateExists reports whether the template snapshot tpl@version exists.
func (m *Manager) TemplateExists(ctx context.Context, poolName string, tpl core.ContainerName, version core.SnapshotName) (bool, error) {
	p, err := m.zfsPool(poolName)
	if err != nil {
		return false, err
	}
	return m.exists(ctx, TemplateDataset(p, tpl)+"@"+version.String())
}

// DestroyTemplate destroys a template dataset and its snapshots. It fails
// while containers are cloned from it. A missing template is success.
func (m *Manager) DestroyTemplate(ctx context.Context, poolName string, tpl core.ContainerName) error {
	p, err := m.zfsPool(poolName)
	if err != nil {
		return err
	}
	if tpl.IsZero() {
		return fmt.Errorf("%w: empty template name", core.ErrInvalidName)
	}
	ds := TemplateDataset(p, tpl)
	ok, err := m.exists(ctx, ds)
	if err != nil || !ok {
		return err
	}
	if _, err := m.run.Run(ctx, zfsDestroySpec(ds)); err != nil {
		return fmt.Errorf("destroy template %s: %w", ds, err)
	}
	return nil
}

// CloneContainerFS creates the container's dataset as a clone of the
// template snapshot tpl@version, mounted at mountpoint. Like
// CreateContainerFS it never reuses an existing dataset.
func (m *Manager) CloneContainerFS(ctx context.Context, poolName string, tpl core.ContainerName, version core.SnapshotName, name core.ContainerName, mountpoint string) error {
	p, err := m.zfsPool(poolName)
	if err != nil {
		return err
	}
	if name.IsZero() || tpl.IsZero() {
		return fmt.Errorf("%w: empty container or template name", core.ErrInvalidName)
	}
	if err := checkMountpoint(mountpoint); err != nil {
		return fmt.Errorf("clone container dataset: %w", err)
	}
	origin := TemplateDataset(p, tpl) + "@" + version.String()
	ok, err := m.exists(ctx, origin)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrTemplateNotFound, origin)
	}
	ds := ContainerDataset(p, name)
	if ok, err := m.exists(ctx, ds); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%w: %s", ErrDatasetExists, ds)
	}
	if _, err := m.run.Run(ctx, execx.Spec{
		Program: execx.Zfs,
		Args:    []string{"clone", "-o", "mountpoint=" + mountpoint, "--", origin, ds},
		Timeout: createTimeout,
	}); err != nil {
		return fmt.Errorf("clone %s to %s: %w", origin, ds, err)
	}
	return nil
}
