// Package storagetest provides an in-memory fake of the storage Manager for
// service and API tests (no ZFS). It mirrors the Manager's semantics:
// rollback past newer snapshots needs discardNewer, volumes kept on delete
// are adopted, quotas below usage fail.
package storagetest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

// Fake is an in-memory storage. Pool "local-zfs" hosts containers,
// "local-dir" is not implemented, anything else does not exist.
type Fake struct {
	mu sync.Mutex
	// FailCreate and FailDestroy make CreateContainerFS / DestroyContainerFS fail.
	FailCreate, FailDestroy error
	// FailSnapshot makes CreateSnapshot fail; FailRollback makes Rollback fail.
	FailSnapshot, FailRollback error
	// UsedGB is the rootfs usage per container; SetQuota below it fails.
	UsedGB map[string]int
	// FailSeal makes SealTemplate fail.
	FailSeal error

	ops       []string
	datasets  map[string]bool
	quotas    map[string]int
	volumes   map[string]map[string]int     // container -> volume -> size
	snapshots map[string][]storage.Snapshot // container -> oldest first
	content   map[string]string             // container -> fake "data" (rolled back)
	snapData  map[string]string             // container@snap -> data at snapshot time
	templates map[string]string             // template -> sealed version ("" = not sealed)
	clones    map[string]string             // container -> template it was cloned from
	clock     time.Time
}

// New returns an empty Fake.
func New() *Fake {
	return &Fake{
		UsedGB: map[string]int{}, datasets: map[string]bool{}, quotas: map[string]int{},
		volumes: map[string]map[string]int{}, snapshots: map[string][]storage.Snapshot{},
		content: map[string]string{}, snapData: map[string]string{},
		templates: map[string]string{}, clones: map[string]string{},
		clock: time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC),
	}
}

func (f *Fake) op(format string, args ...any) { f.ops = append(f.ops, fmt.Sprintf(format, args...)) }

// Ops returns the mutating operations in order.
func (f *Fake) Ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ops)
}

// Has reports whether the container's rootfs dataset exists.
func (f *Fake) Has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.datasets[name]
}

// AddDataset makes a (leftover) rootfs dataset exist.
func (f *Fake) AddDataset(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.datasets[name] = true
}

// Quota returns the container's quota in GB (0 = none).
func (f *Fake) Quota(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.quotas[name]
}

// VolumeNames returns the container's volumes, sorted.
func (f *Fake) VolumeNames(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for v := range f.volumes[name] {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

// SetContent sets the fake data of a container (what a snapshot captures).
func (f *Fake) SetContent(name, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.content[name] = data
}

// Content returns the fake data of a container.
func (f *Fake) Content(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.content[name]
}

// CanHostContainers implements the containers.Storage method.
func (f *Fake) CanHostContainers(pool string) error {
	switch pool {
	case "local-zfs":
		return nil
	case "local-dir":
		return storage.ErrNotImplemented
	case "offline":
		return fmt.Errorf("%w: offline: ZFS pool \"gone\" is not imported", storage.ErrPoolUnavailable)
	}
	return fmt.Errorf("%w: %q", storage.ErrPoolNotFound, pool)
}

// CreateContainerFS records the dataset.
func (f *Fake) CreateContainerFS(_ context.Context, _ string, name core.ContainerName, mount string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("create:%s@%s", name, mount)
	if f.FailCreate != nil {
		return f.FailCreate
	}
	if f.datasets[name.String()] {
		return storage.ErrDatasetExists
	}
	f.datasets[name.String()] = true
	return nil
}

// DestroyContainerFS removes the dataset, its quota and snapshots.
func (f *Fake) DestroyContainerFS(_ context.Context, _ string, name core.ContainerName) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("destroy:%s", name)
	if f.FailDestroy != nil {
		return f.FailDestroy
	}
	n := name.String()
	delete(f.datasets, n)
	delete(f.quotas, n)
	delete(f.snapshots, n)
	delete(f.content, n)
	return nil
}

// ContainerFSExists reports whether the dataset exists.
func (f *Fake) ContainerFSExists(_ context.Context, _ string, name core.ContainerName) (bool, error) {
	return f.Has(name.String()), nil
}

// SetQuota records a quota; below UsedGB fails like ZFS.
func (f *Fake) SetQuota(_ context.Context, _ string, name core.ContainerName, gb int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("quota:%s=%d", name, gb)
	if gb > 0 && gb < f.UsedGB[name.String()] {
		return fmt.Errorf("%w: %s", storage.ErrQuotaBelowUsage, name)
	}
	f.quotas[name.String()] = gb
	return nil
}

// DiskUsed returns UsedGB in bytes.
func (f *Fake) DiskUsed(_ context.Context, _ string, name core.ContainerName) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return uint64(f.UsedGB[name.String()]) << 30, nil
}

// VolumePath returns a fixed host path.
func (f *Fake) VolumePath(name core.ContainerName, vol core.VolumeName) string {
	return "/var/lib/arilbox/volumes/" + name.String() + "/" + vol.String()
}

// CreateVolume creates or adopts a volume.
func (f *Fake) CreateVolume(_ context.Context, _ string, name core.ContainerName, v storage.VolumeSpec, _, _ int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.volumes[name.String()] == nil {
		f.volumes[name.String()] = map[string]int{}
	}
	_, adopted := f.volumes[name.String()][v.Name.String()]
	f.volumes[name.String()][v.Name.String()] = v.SizeGB
	if adopted {
		f.op("adopt-volume:%s/%s", name, v.Name)
	} else {
		f.op("create-volume:%s/%s", name, v.Name)
	}
	return adopted, nil
}

// DestroyVolume removes one volume.
func (f *Fake) DestroyVolume(_ context.Context, _ string, name core.ContainerName, vol core.VolumeName) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("destroy-volume:%s/%s", name, vol)
	delete(f.volumes[name.String()], vol.String())
	return nil
}

// DestroyVolumes removes all volumes of a container.
func (f *Fake) DestroyVolumes(_ context.Context, _ string, name core.ContainerName) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("destroy-volumes:%s", name)
	delete(f.volumes, name.String())
	return nil
}

// Volumes lists a container's volumes.
func (f *Fake) Volumes(_ context.Context, _ string, name core.ContainerName) ([]storage.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []storage.Volume{}
	for v, size := range f.volumes[name.String()] {
		out = append(out, storage.Volume{Name: v, SizeGB: size, UsedBytes: 1 << 20})
	}
	slices.SortFunc(out, func(a, b storage.Volume) int { return compare(a.Name, b.Name) })
	return out, nil
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Snapshots lists a container's snapshots, oldest first.
func (f *Fake) Snapshots(_ context.Context, _ string, name core.ContainerName) ([]storage.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.snapshots[name.String()]), nil
}

// CreateSnapshot records a snapshot of the current content.
func (f *Fake) CreateSnapshot(_ context.Context, _ string, name core.ContainerName, snap core.SnapshotName, includeVolumes bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("snapshot:%s@%s volumes=%v", name, snap, includeVolumes)
	if f.FailSnapshot != nil {
		return f.FailSnapshot
	}
	n := name.String()
	for _, s := range f.snapshots[n] {
		if s.Name == snap.String() {
			return fmt.Errorf("%w: %s", storage.ErrSnapshotExists, snap)
		}
	}
	vols := []string{}
	if includeVolumes {
		for v := range f.volumes[n] {
			vols = append(vols, v)
		}
		slices.Sort(vols)
	}
	f.clock = f.clock.Add(time.Minute)
	f.snapshots[n] = append(f.snapshots[n], storage.Snapshot{Name: snap.String(), CreatedAt: f.clock, Volumes: vols})
	f.snapData[n+"@"+snap.String()] = f.content[n]
	return nil
}

func (f *Fake) index(name string, snap core.SnapshotName) int {
	return slices.IndexFunc(f.snapshots[name], func(s storage.Snapshot) bool { return s.Name == snap.String() })
}

// DeleteSnapshot removes a snapshot.
func (f *Fake) DeleteSnapshot(_ context.Context, _ string, name core.ContainerName, snap core.SnapshotName) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("delete-snapshot:%s@%s", name, snap)
	i := f.index(name.String(), snap)
	if i < 0 {
		return fmt.Errorf("%w: %s", storage.ErrSnapshotNotFound, snap)
	}
	f.snapshots[name.String()] = slices.Delete(f.snapshots[name.String()], i, i+1)
	return nil
}

// NewerSnapshots returns the snapshots after snap.
func (f *Fake) NewerSnapshots(_ context.Context, _ string, name core.ContainerName, snap core.SnapshotName) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.index(name.String(), snap)
	if i < 0 {
		return nil, fmt.Errorf("%w: %s", storage.ErrSnapshotNotFound, snap)
	}
	out := []string{}
	for _, s := range f.snapshots[name.String()][i+1:] {
		out = append(out, s.Name)
	}
	return out, nil
}

// Rollback restores the content saved by snap, destroying newer snapshots
// only with discardNewer.
func (f *Fake) Rollback(_ context.Context, _ string, name core.ContainerName, snap core.SnapshotName, discardNewer bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("rollback:%s@%s discard=%v", name, snap, discardNewer)
	if f.FailRollback != nil {
		return f.FailRollback
	}
	n := name.String()
	i := f.index(n, snap)
	if i < 0 {
		return fmt.Errorf("%w: %s", storage.ErrSnapshotNotFound, snap)
	}
	if newer := f.snapshots[n][i+1:]; len(newer) > 0 {
		if !discardNewer {
			names := make([]string, len(newer))
			for j, s := range newer {
				names[j] = s.Name
			}
			return &storage.NotLatestError{Snapshot: snap.String(), Newer: names}
		}
		f.snapshots[n] = f.snapshots[n][:i+1]
	}
	f.content[n] = f.snapData[n+"@"+snap.String()]
	return nil
}

// Templates returns the templates and their sealed versions ("" while
// being built).
func (f *Fake) Templates() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.templates {
		out[k] = v
	}
	return out
}

// ClonedFrom returns the template a container was cloned from.
func (f *Fake) ClonedFrom(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clones[name]
}

// CreateTemplateFS records an unsealed template.
func (f *Fake) CreateTemplateFS(_ context.Context, _ string, tpl core.ContainerName, mount string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("create-template:%s@%s", tpl, mount)
	if _, ok := f.templates[tpl.String()]; ok {
		return storage.ErrDatasetExists
	}
	f.templates[tpl.String()] = ""
	return nil
}

// SealTemplate records the template's version.
func (f *Fake) SealTemplate(_ context.Context, _ string, tpl core.ContainerName, version core.SnapshotName) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("seal-template:%s@%s", tpl, version)
	if f.FailSeal != nil {
		return f.FailSeal
	}
	if _, ok := f.templates[tpl.String()]; !ok {
		return fmt.Errorf("%w: %s", storage.ErrTemplateNotFound, tpl)
	}
	f.templates[tpl.String()] = version.String()
	return nil
}

// TemplateExists reports whether tpl@version is sealed.
func (f *Fake) TemplateExists(_ context.Context, _ string, tpl core.ContainerName, version core.SnapshotName) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.templates[tpl.String()]
	return ok && v == version.String() && v != "", nil
}

// DestroyTemplate removes a template; one with clones fails like ZFS.
func (f *Fake) DestroyTemplate(_ context.Context, _ string, tpl core.ContainerName) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.templates[tpl.String()]; !ok {
		return nil
	}
	for c, t := range f.clones {
		if t == tpl.String() && f.datasets[c] {
			return fmt.Errorf("template %s has dependent clones", tpl)
		}
	}
	f.op("destroy-template:%s", tpl)
	delete(f.templates, tpl.String())
	return nil
}

// CloneContainerFS records a container dataset cloned from tpl@version.
func (f *Fake) CloneContainerFS(_ context.Context, _ string, tpl core.ContainerName, version core.SnapshotName, name core.ContainerName, mount string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.op("clone:%s@%s->%s@%s", tpl, version, name, mount)
	if f.FailCreate != nil {
		return f.FailCreate
	}
	if v, ok := f.templates[tpl.String()]; !ok || v != version.String() {
		return fmt.Errorf("%w: %s@%s", storage.ErrTemplateNotFound, tpl, version)
	}
	if f.datasets[name.String()] {
		return storage.ErrDatasetExists
	}
	f.datasets[name.String()] = true
	f.clones[name.String()] = tpl.String()
	return nil
}
