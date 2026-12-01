// Package containers is the service behind the container API: it validates
// requests, keeps metadata for Arilbox-managed containers and builds the jobs
// that change them. Only containers recorded in the database are listed or
// touched; other LXC containers on the host are invisible to Arilbox.
package containers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

// Job kinds.
const (
	KindCreate  jobs.Kind = "container.create"
	KindStart   jobs.Kind = "container.start"
	KindStop    jobs.Kind = "container.stop"
	KindRestart jobs.Kind = "container.restart"
	KindDelete  jobs.Kind = "container.delete"
	KindUpdate  jobs.Kind = "container.update"
	// Snapshot jobs (M4).
	KindSnapshot       jobs.Kind = "container.snapshot"
	KindRestore        jobs.Kind = "container.restore"
	KindSnapshotDelete jobs.Kind = "container.snapshot_delete"
)

// MaxVolumes bounds the volumes of one container.
const MaxVolumes = 16

// Errors returned by the service (in addition to the arilxc ones).
var (
	// ErrInvalidRequest means a request field is invalid.
	ErrInvalidRequest = errors.New("invalid request")
	// ErrNotImplemented means a requested feature belongs to a later milestone.
	ErrNotImplemented = arilxc.ErrNotImplemented
	// ErrGPUUnavailable means a GPU was requested but the host has no
	// usable NVIDIA GPU (capabilities.nvidia = false).
	ErrGPUUnavailable = errors.New("no NVIDIA GPU available")
)

// Storage is what the service needs from the storage layer.
type Storage interface {
	CanHostContainers(pool string) error
	CreateContainerFS(ctx context.Context, pool string, name core.ContainerName, mountpoint string) error
	DestroyContainerFS(ctx context.Context, pool string, name core.ContainerName) error
	ContainerFSExists(ctx context.Context, pool string, name core.ContainerName) (bool, error)
	SetQuota(ctx context.Context, pool string, name core.ContainerName, gb int) error
	DiskUsed(ctx context.Context, pool string, name core.ContainerName) (uint64, error)

	VolumePath(name core.ContainerName, vol core.VolumeName) string
	CreateVolume(ctx context.Context, pool string, name core.ContainerName, v storage.VolumeSpec, uid, gid int) (adopted bool, err error)
	DestroyVolume(ctx context.Context, pool string, name core.ContainerName, vol core.VolumeName) error
	DestroyVolumes(ctx context.Context, pool string, name core.ContainerName) error
	Volumes(ctx context.Context, pool string, name core.ContainerName) ([]storage.Volume, error)

	Snapshots(ctx context.Context, pool string, name core.ContainerName) ([]storage.Snapshot, error)
	CreateSnapshot(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName, includeVolumes bool) error
	DeleteSnapshot(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName) error
	NewerSnapshots(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName) ([]string, error)
	Rollback(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName, discardNewer bool) error

	CreateTemplateFS(ctx context.Context, pool string, tpl core.ContainerName, mountpoint string) error
	SealTemplate(ctx context.Context, pool string, tpl core.ContainerName, version core.SnapshotName) error
	TemplateExists(ctx context.Context, pool string, tpl core.ContainerName, version core.SnapshotName) (bool, error)
	DestroyTemplate(ctx context.Context, pool string, tpl core.ContainerName) error
	CloneContainerFS(ctx context.Context, pool string, tpl core.ContainerName, version core.SnapshotName, name core.ContainerName, mountpoint string) error
}

// Runner is what the service needs from the job runner.
type Runner interface {
	Submit(ctx context.Context, spec jobs.Spec) (string, error)
	Busy(target string) bool
}

// logTailer is implemented by backends that keep per-container logs.
type logTailer interface {
	LogTail(name core.ContainerName, n int) []string
}

// Options configures a Service.
type Options struct {
	Backend        arilxc.ContainerBackend
	Storage        Storage
	Jobs           Runner
	Store          *Store
	Bridge         string                               // managed bridge
	DefaultStorage string                               // pool used when a request names none
	DefaultTpl     arilxc.Template                      // template used when a request names none
	RootfsPath     func(name core.ContainerName) string // where the backend expects the rootfs
	PrepareRootfs  func(name core.ContainerName) error  // recreate an empty rootfs dir before LXC destroy
	GPUAvailable   func(ctx context.Context) bool       // NVIDIA GPU usable (SPEC §10); nil means no
	Logger         *slog.Logger
	Now            func() time.Time
}

// Service implements container operations.
type Service struct {
	o       Options
	tplLock chan struct{} // serializes template builds; held by sending
}

// New returns a Service.
func New(o Options) *Service {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{o: o, tplLock: make(chan struct{}, 1)}
}

// Container is a managed container: runtime state merged with metadata.
type Container struct {
	arilxc.ContainerInfo
	Storage     string
	Limits      arilxc.Limits
	Bridge      string
	GPUs        []int // with GPU: the GPU indices; empty means all
	Nesting     bool
	Autostart   bool
	Description string
	Volumes     []VolumeInfo
	// DiskUsedBytes is the rootfs usage; filled in by Get only (List skips
	// the per-container ZFS calls).
	DiskUsedBytes uint64
}

// VolumeInfo is a volume as shown to clients.
type VolumeInfo struct {
	VolumeRecord
	UsedBytes uint64
}

func merge(r Record, info arilxc.ContainerInfo, found bool) Container {
	if !found {
		// Recorded but missing from LXC: show it so the user can delete it.
		info = arilxc.ContainerInfo{Name: r.Name, State: arilxc.StateError, IPv4: []string{}, IPv6: []string{}}
	}
	info.CreatedAt = r.CreatedAt
	info.Template = r.Template
	info.GPU = r.GPU
	info.AppID = r.AppID
	return Container{
		ContainerInfo: info,
		Storage:       r.Storage,
		Limits:        r.Limits,
		Bridge:        r.Bridge,
		GPUs:          r.GPUs,
		Nesting:       r.Nesting,
		Autostart:     r.Autostart,
		Description:   r.Description,
		Volumes:       volumeInfos(r.Volumes),
	}
}

func volumeInfos(recs []VolumeRecord) []VolumeInfo {
	out := make([]VolumeInfo, len(recs))
	for i, v := range recs {
		out[i] = VolumeInfo{VolumeRecord: v}
	}
	return out
}

// List returns all managed containers sorted by name.
func (s *Service) List(ctx context.Context) ([]Container, error) {
	recs, err := s.o.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	infos, err := s.o.Backend.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	byName := make(map[string]arilxc.ContainerInfo, len(infos))
	for _, i := range infos {
		byName[i.Name] = i
	}
	out := make([]Container, 0, len(recs))
	for _, r := range recs {
		info, ok := byName[r.Name]
		out = append(out, merge(r, info, ok))
	}
	return out, nil
}

// Get returns one managed container, or arilxc.ErrNotFound.
func (s *Service) Get(ctx context.Context, name core.ContainerName) (Container, error) {
	r, err := s.o.Store.Get(ctx, name.String())
	if errors.Is(err, errNoRecord) {
		return Container{}, fmt.Errorf("%w: %s", arilxc.ErrNotFound, name)
	}
	if err != nil {
		return Container{}, err
	}
	info, err := s.o.Backend.Info(ctx, name)
	var c Container
	switch {
	case errors.Is(err, arilxc.ErrNotFound):
		c = merge(r, arilxc.ContainerInfo{}, false)
	case err != nil:
		return Container{}, err
	default:
		c = merge(r, info, true)
	}
	s.addUsage(ctx, &c)
	return c, nil
}

// addUsage fills in disk and volume usage. Usage is informational: a ZFS
// error is logged and leaves the numbers at zero.
func (s *Service) addUsage(ctx context.Context, c *Container) {
	name, err := core.ParseContainerName(c.Name)
	if err != nil {
		return
	}
	if used, err := s.o.Storage.DiskUsed(ctx, c.Storage, name); err == nil {
		c.DiskUsedBytes = used
	} else {
		s.o.Logger.DebugContext(ctx, "disk usage unavailable", slog.String("name", c.Name), slog.String("error", err.Error()))
	}
	if len(c.Volumes) == 0 {
		return
	}
	vols, err := s.o.Storage.Volumes(ctx, c.Storage, name)
	if err != nil {
		return
	}
	for i := range c.Volumes {
		for _, v := range vols {
			if v.Name == c.Volumes[i].Name {
				c.Volumes[i].UsedBytes = v.UsedBytes
			}
		}
	}
}

// Console opens an interactive root shell in a running managed container.
// The caller must Close it.
func (s *Service) Console(ctx context.Context, name core.ContainerName, size arilxc.TermSize) (arilxc.Console, error) {
	if err := s.mustBeManaged(ctx, name); err != nil {
		return nil, err
	}
	return s.o.Backend.Console(ctx, name, size)
}

// Log returns up to n trailing lines of a managed container's LXC log
// (empty if the backend keeps none).
func (s *Service) Log(ctx context.Context, name core.ContainerName, n int) ([]string, error) {
	if err := s.mustBeManaged(ctx, name); err != nil {
		return nil, err
	}
	lt, ok := s.o.Backend.(logTailer)
	if !ok {
		return []string{}, nil
	}
	lines := lt.LogTail(name, n)
	if lines == nil {
		lines = []string{}
	}
	return lines, nil
}

func (s *Service) mustBeManaged(ctx context.Context, name core.ContainerName) error {
	_, err := s.o.Store.Get(ctx, name.String())
	if errors.Is(err, errNoRecord) {
		return fmt.Errorf("%w: %s", arilxc.ErrNotFound, name)
	}
	return err
}

// CreateRequest is a validated-name request to create a container.
type CreateRequest struct {
	Name        core.ContainerName
	Distro      string
	Release     string
	Storage     string
	Limits      arilxc.Limits
	Bridge      string
	NetworkMode string
	GPU         bool
	GPUs        []int // with GPU: indices to expose; empty means all
	Nesting     bool
	Autostart   bool
	Volumes     []VolumeRequest
	Description string
	// Base, when set, clones the container from a prepared template
	// instead of downloading Distro/Release (internal use: apps). It is
	// read when the steps run, so an earlier step may fill it in.
	Base *Base
	// AppID marks the container as an app's (internal use: apps).
	AppID string
}

// Base is a sealed template version to clone a container from (SPEC §5.5).
type Base struct {
	Template core.ContainerName
	Version  core.SnapshotName
	Distro   arilxc.DistroConfig
}

// VolumeRequest is one data volume to create (or adopt) with a container.
type VolumeRequest struct {
	Name   core.VolumeName
	SizeGB int // 0 = no limit
	Path   core.MountPath
}

// validateVolumes checks count, sizes and that names and mount paths are
// unique and not nested in each other (bind mount order would matter).
func validateVolumes(vols []VolumeRequest) error {
	if len(vols) > MaxVolumes {
		return invalid("at most %d volumes", MaxVolumes)
	}
	names := map[string]bool{}
	for i, v := range vols {
		if v.Name.String() == "" || v.Path.String() == "" {
			return invalid("volume %d: name and mount are required", i+1)
		}
		if v.SizeGB < 0 || v.SizeGB > arilxc.MaxDiskGB {
			return fmt.Errorf("%w: volume %s: size_gb must be 0-%d", arilxc.ErrInvalidLimits, v.Name, arilxc.MaxDiskGB)
		}
		if names[v.Name.String()] {
			return invalid("volume name %s is used twice", v.Name)
		}
		names[v.Name.String()] = true
		for _, w := range vols[:i] {
			a, b := v.Path.String(), w.Path.String()
			if a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/") {
				return invalid("volume mounts %s and %s overlap", b, a)
			}
		}
	}
	return nil
}

// checkGPU validates a GPU request: indices only with gpu, each valid, and
// the host must have a usable NVIDIA GPU.
func (s *Service) checkGPU(ctx context.Context, gpu bool, gpus []int) error {
	if !gpu {
		if len(gpus) > 0 {
			return invalid("gpus requires gpu = true")
		}
		return nil
	}
	if err := arilxc.ValidateGPUs(gpus); err != nil {
		return invalid("%v", err)
	}
	if s.o.GPUAvailable == nil || !s.o.GPUAvailable(ctx) {
		return ErrGPUUnavailable
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidRequest}, args...)...)
}

// Create validates req, checks for conflicts and submits the create job.
//
// Steps: create_dataset (+ quota) → create_volumes → create_rootfs → record.
// A volume kept from an earlier container with this name is adopted with
// its data; undoing a failed create removes only volumes it created.
func (s *Service) Create(ctx context.Context, req CreateRequest) (string, error) {
	if req.Base != nil || req.AppID != "" {
		return "", invalid("base templates and app ids are for apps only")
	}
	steps, err := s.CreateSteps(ctx, req)
	if err != nil {
		return "", err
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindCreate, Target: req.Name.String(), Steps: steps})
}

// CreateSteps validates req, checks for conflicts and returns the create
// steps (see Create) for use in a larger job such as an app install. The
// caller's job must target req.Name. With req.Base, create_dataset clones
// the template and create_rootfs only defines the container.
func (s *Service) CreateSteps(ctx context.Context, req CreateRequest) ([]jobs.Step, error) {
	if req.Name.IsZero() {
		return nil, invalid("name is required")
	}
	if strings.HasPrefix(req.Name.String(), BuilderPrefix) {
		return nil, fmt.Errorf("%w: names starting with %q are reserved for template builders", core.ErrInvalidName, BuilderPrefix)
	}
	if err := s.checkGPU(ctx, req.GPU, req.GPUs); err != nil {
		return nil, err
	}
	if err := validateVolumes(req.Volumes); err != nil {
		return nil, err
	}
	var tpl arilxc.Template
	tplName := ""
	if req.Base == nil {
		distro, release := req.Distro, req.Release
		if distro == "" && release == "" {
			distro, release = s.o.DefaultTpl.Distro, s.o.DefaultTpl.Release
		}
		var err error
		if tpl, err = arilxc.ParseTemplate(distro, release); err != nil {
			return nil, err
		}
		tplName = tpl.String()
	}
	pool := req.Storage
	if pool == "" {
		pool = s.o.DefaultStorage
	}
	if pool == "" {
		return nil, fmt.Errorf("%w: no storage pool is configured (see /etc/arilbox/config.toml)", storage.ErrPoolUnavailable)
	}
	if err := s.o.Storage.CanHostContainers(pool); err != nil {
		return nil, err
	}
	if err := arilxc.ValidateLimits(req.Limits); err != nil {
		return nil, err
	}
	if req.Bridge != "" && req.Bridge != s.o.Bridge {
		return nil, invalid("network.bridge must be %q (other bridges are not supported yet)", s.o.Bridge)
	}
	if req.NetworkMode != "" && req.NetworkMode != "dhcp" {
		return nil, invalid("network.mode must be \"dhcp\"")
	}
	if len(req.Description) > 1024 {
		return nil, invalid("description is longer than 1024 characters")
	}

	if err := s.checkFree(ctx, req.Name, pool); err != nil {
		return nil, err
	}

	name := req.Name
	var mounts []arilxc.Mount
	var volRecs []VolumeRecord
	for _, v := range req.Volumes {
		mounts = append(mounts, arilxc.Mount{HostPath: s.o.Storage.VolumePath(name, v.Name), Path: v.Path})
		volRecs = append(volRecs, VolumeRecord{Name: v.Name.String(), SizeGB: v.SizeGB, Path: v.Path.String()})
	}
	spec := arilxc.CreateSpec{
		Name:      req.Name,
		Template:  tpl,
		Storage:   pool,
		Limits:    req.Limits,
		Network:   arilxc.Network{Bridge: s.o.Bridge, Mode: "dhcp"},
		GPU:       req.GPU,
		GPUs:      slices.Clone(req.GPUs),
		Nesting:   req.Nesting,
		Autostart: req.Autostart,
		Mounts:    mounts,
	}
	// A Base may still be empty here: an earlier step of the caller's job
	// (ensure_template) fills it in, so it is read when the steps run.
	base := req.Base
	rec := Record{
		Name: req.Name.String(), Storage: pool, Template: tplName, Limits: req.Limits,
		Bridge: s.o.Bridge, GPU: req.GPU, GPUs: slices.Clone(req.GPUs), Nesting: req.Nesting,
		Autostart: req.Autostart, Description: req.Description, Volumes: volRecs, AppID: req.AppID,
	}
	vols := req.Volumes
	var createdVols []core.VolumeName // to undo; adopted volumes are kept
	steps := []jobs.Step{
		jobs.StepFunc{
			StepID: "create_dataset", StepLabel: "Creating storage",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				if base != nil {
					if base.Template.IsZero() || base.Version.String() == "" {
						return errors.New("create: the base template is not ready")
					}
					jc.Logf("Cloning template %s@%s", base.Template, base.Version)
					if err := s.o.Storage.CloneContainerFS(ctx, pool, base.Template, base.Version, name, s.o.RootfsPath(name)); err != nil {
						return err
					}
				} else if err := s.o.Storage.CreateContainerFS(ctx, pool, name, s.o.RootfsPath(name)); err != nil {
					return err
				}
				if gb := req.Limits.DiskGB; gb > 0 {
					jc.Logf("Disk quota: %d GiB", gb)
					return s.o.Storage.SetQuota(ctx, pool, name, gb)
				}
				return nil
			},
			// Tears down everything, including a half-created LXC definition
			// left by a failed create_rootfs: the dataset must go first, since
			// LXC cannot remove a rootfs that is still a mountpoint.
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
				return s.destroyAll(ctx, jc, name, pool)
			},
		},
		jobs.StepFunc{
			StepID: "create_volumes", StepLabel: "Creating volumes",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				for _, v := range vols {
					adopted, err := s.o.Storage.CreateVolume(ctx, pool, name,
						storage.VolumeSpec{Name: v.Name, SizeGB: v.SizeGB}, arilxc.ContainerRootHostID, arilxc.ContainerRootHostID)
					if !adopted && err == nil {
						createdVols = append(createdVols, v.Name)
					}
					if err != nil {
						return err
					}
					if adopted {
						jc.Logf("Volume %s: reusing the kept volume and its data", v.Name)
					} else {
						jc.Logf("Volume %s: created, mounted at %s", v.Name, v.Path)
					}
				}
				return nil
			},
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
				var errs []error
				for _, v := range createdVols {
					errs = append(errs, s.o.Storage.DestroyVolume(ctx, pool, name, v))
				}
				return errors.Join(errs...)
			},
		},
		jobs.StepFunc{
			StepID: "create_rootfs", StepLabel: "Downloading template and creating container",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				spec := spec
				if base == nil {
					jc.Logf("Template %s (the first download can take a few minutes)", tpl)
				} else {
					if err := arilxc.ValidateDistroConfig(base.Distro); err != nil {
						return err
					}
					d := base.Distro
					d.Includes = slices.Clone(d.Includes)
					spec.Prepared = &d
				}
				if err := s.o.Backend.Create(ctx, spec); err != nil {
					s.logTail(jc, name)
					if errors.Is(err, arilxc.ErrTemplateDownload) {
						return coded{"template_download_failed", "Creating the container from the template failed", err}
					}
					return err
				}
				return nil
			},
		},
		jobs.StepFunc{
			StepID: "record", StepLabel: "Saving container",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				r := rec
				r.CreatedAt = s.o.Now()
				if base != nil {
					r.Template = base.Template.String()
				}
				return s.o.Store.Insert(ctx, r)
			},
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
				return s.o.Store.Delete(ctx, name.String())
			},
		},
	}
	return steps, nil
}

// checkFree returns ErrExists if the name is taken by a managed container, by
// any LXC container (also unmanaged ones) or by a leftover dataset.
func (s *Service) checkFree(ctx context.Context, name core.ContainerName, pool string) error {
	if s.o.Jobs.Busy(name.String()) {
		return fmt.Errorf("%w: %s", jobs.ErrTargetBusy, name)
	}
	if _, err := s.o.Store.Get(ctx, name.String()); err == nil {
		return fmt.Errorf("%w: %s", arilxc.ErrExists, name)
	} else if !errors.Is(err, errNoRecord) {
		return err
	}
	if _, err := s.o.Backend.Info(ctx, name); err == nil {
		return fmt.Errorf("%w: %s (an LXC container with this name exists)", arilxc.ErrExists, name)
	} else if !errors.Is(err, arilxc.ErrNotFound) {
		return err
	}
	exists, err := s.o.Storage.ContainerFSExists(ctx, pool, name)
	if err != nil {
		return err
	}
	if exists {
		return fmt.Errorf("%w: %s (a dataset with this name exists)", arilxc.ErrExists, name)
	}
	return nil
}

// destroyAll removes the container's dataset and then its LXC definition.
// The dataset goes first so LXC never has to delete a mounted filesystem;
// an empty rootfs directory is recreated for LXC's own cleanup. Missing
// pieces are fine.
func (s *Service) destroyAll(ctx context.Context, jc *jobs.Ctx, name core.ContainerName, pool string) error {
	if err := s.o.Backend.Kill(ctx, name); err != nil && !errors.Is(err, arilxc.ErrNotFound) {
		return err
	}
	if err := s.o.Storage.DestroyContainerFS(ctx, pool, name); err != nil {
		return err
	}
	if _, err := s.o.Backend.Info(ctx, name); errors.Is(err, arilxc.ErrNotFound) {
		return nil
	}
	if s.o.PrepareRootfs != nil {
		if err := s.o.PrepareRootfs(name); err != nil {
			return err
		}
	}
	if err := s.o.Backend.Destroy(ctx, name); err != nil && !errors.Is(err, arilxc.ErrNotFound) {
		s.logTail(jc, name)
		return err
	}
	return nil
}

func (s *Service) logTail(jc *jobs.Ctx, name core.ContainerName) {
	lt, ok := s.o.Backend.(logTailer)
	if !ok {
		return
	}
	lines := lt.LogTail(name, 40)
	if len(lines) == 0 {
		return
	}
	jc.Logf("Last %d lines of the container log:", len(lines))
	for _, l := range lines {
		jc.Logf("  %s", l)
	}
}

// coded is a job error with a stable code and safe message.
type coded struct {
	code, msg string
	err       error
}

func (c coded) Error() string           { return c.err.Error() }
func (c coded) Unwrap() error           { return c.err }
func (c coded) JobErrorCode() string    { return c.code }
func (c coded) JobErrorMessage() string { return c.msg }

// managed returns the record and current state of a managed container.
func (s *Service) managed(ctx context.Context, name core.ContainerName) (Container, error) {
	if s.o.Jobs.Busy(name.String()) {
		return Container{}, fmt.Errorf("%w: %s", jobs.ErrTargetBusy, name)
	}
	return s.Get(ctx, name)
}

func (s *Service) startStep(name core.ContainerName) jobs.Step {
	return jobs.StepFunc{
		StepID: "start", StepLabel: "Starting container",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			err := s.o.Backend.Start(ctx, name)
			switch {
			case errors.Is(err, arilxc.ErrNoNetwork):
				jc.Logf("Warning: the container is running but has no IPv4 address yet")
				return nil
			case err != nil:
				s.logTail(jc, name)
				return err
			}
			if info, err := s.o.Backend.Info(ctx, name); err == nil && len(info.IPv4) > 0 {
				jc.Logf("IPv4 address: %s", info.IPv4[0])
			}
			return nil
		},
	}
}

func (s *Service) stopStep(name core.ContainerName, timeout time.Duration) jobs.Step {
	return jobs.StepFunc{
		StepID: "stop", StepLabel: "Stopping container",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			jc.Logf("Shutting down (forced after %s)", timeout)
			return s.o.Backend.Stop(ctx, name, timeout)
		},
	}
}

// Start submits a start job for a stopped container.
func (s *Service) Start(ctx context.Context, name core.ContainerName) (string, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	if c.State != arilxc.StateStopped {
		return "", fmt.Errorf("%w: %s is %s", arilxc.ErrWrongState, name, c.State)
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindStart, Target: name.String(), Steps: []jobs.Step{s.startStep(name)}})
}

// MaxStopTimeout bounds the graceful shutdown timeout a client may request.
const MaxStopTimeout = 10 * time.Minute

// Stop submits a stop job for a running container.
func (s *Service) Stop(ctx context.Context, name core.ContainerName, timeout time.Duration) (string, error) {
	if timeout < 0 || timeout > MaxStopTimeout {
		return "", invalid("timeout_s must be 0-%d", int(MaxStopTimeout.Seconds()))
	}
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	if c.State != arilxc.StateRunning && c.State != arilxc.StateFrozen {
		return "", fmt.Errorf("%w: %s is %s", arilxc.ErrWrongState, name, c.State)
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindStop, Target: name.String(), Steps: []jobs.Step{s.stopStep(name, timeout)}})
}

// Restart submits a stop+start job for a running container.
func (s *Service) Restart(ctx context.Context, name core.ContainerName) (string, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	if c.State != arilxc.StateRunning {
		return "", fmt.Errorf("%w: %s is %s", arilxc.ErrWrongState, name, c.State)
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindRestart, Target: name.String(),
		Steps: []jobs.Step{s.stopStep(name, 30*time.Second), s.startStep(name)}})
}

// Delete submits a delete job. A running container needs force (it is then
// killed). With keepVolumes the volume datasets survive (a container
// created later with the same name and volume names adopts them).
// Deletion cannot be undone, so its steps have no compensation.
//
// Steps: [kill] → destroy → [destroy_volumes] → forget.
func (s *Service) Delete(ctx context.Context, name core.ContainerName, force, keepVolumes bool) (string, error) {
	steps, err := s.DeleteSteps(ctx, name, force, keepVolumes)
	if err != nil {
		return "", err
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindDelete, Target: name.String(), Steps: steps})
}

// DeleteSteps checks the container can be deleted and returns the delete
// steps (see Delete) for use in a larger job such as an app uninstall.
func (s *Service) DeleteSteps(ctx context.Context, name core.ContainerName, force, keepVolumes bool) ([]jobs.Step, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return nil, err
	}
	if c.State != arilxc.StateStopped && c.State != arilxc.StateError && !force {
		return nil, fmt.Errorf("%w: %s is %s (stop it first or use force=true)", arilxc.ErrWrongState, name, c.State)
	}
	pool := c.Storage
	var steps []jobs.Step
	if c.State != arilxc.StateStopped && c.State != arilxc.StateError {
		steps = append(steps, jobs.StepFunc{
			StepID: "kill", StepLabel: "Stopping container",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Backend.Kill(ctx, name) },
		})
	}
	steps = append(steps,
		jobs.StepFunc{
			StepID: "destroy", StepLabel: "Deleting container and storage",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.destroyAll(ctx, jc, name, pool) },
		},
	)
	if keepVolumes {
		steps = append(steps, jobs.StepFunc{
			StepID: "keep_volumes", StepLabel: "Keeping volumes",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				jc.Logf("Volumes are kept; a new container named %s with the same volume names reuses them", name)
				return nil
			},
		})
	} else {
		steps = append(steps, jobs.StepFunc{
			StepID: "destroy_volumes", StepLabel: "Deleting volumes",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Storage.DestroyVolumes(ctx, pool, name) },
		})
	}
	steps = append(steps,
		jobs.StepFunc{
			StepID: "forget", StepLabel: "Removing container record",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Store.Delete(ctx, name.String()) },
		},
	)
	return steps, nil
}
