package catalog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/secrets"
)

// Job kinds of app operations.
const (
	KindInstall   = "app.install"
	KindUpdate    = "app.update"
	KindUninstall = "app.uninstall"
)

// More errors of the apps service.
var (
	// ErrUpToDate means the installed version is the catalog's version.
	ErrUpToDate = errors.New("app is up to date")
	// ErrInsufficient means the host lacks the memory or disk an app needs.
	ErrInsufficient = errors.New("not enough resources")
)

// Health of an installed app.
const (
	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
	HealthStopped   = "stopped"
	HealthUnknown   = "unknown"
)

// Timeouts of app steps (each command is also bounded inside the container).
const (
	pullTimeout     = 60 * time.Minute
	startAppTimeout = 10 * time.Minute
	healthInterval  = 3 * time.Second
	listHealthLimit = 3 * time.Second
)

// Runner is what the service needs from the job runner.
type Runner interface {
	Submit(ctx context.Context, spec jobs.Spec) (string, error)
	Busy(target string) bool
}

// Snapshotter is what update needs from storage.
type Snapshotter interface {
	CreateSnapshot(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName, includeVolumes bool) error
	Rollback(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName, discardNewer bool) error
}

// Capacity reports the host's memory and a pool's free space in bytes.
type Capacity func(ctx context.Context, pool string) (memoryBytes, diskAvailableBytes uint64, err error)

// Options configures the apps service.
type Options struct {
	Catalog      func() *Catalog // the current catalog
	Containers   *containers.Service
	Backend      arilxc.ContainerBackend
	Storage      Snapshotter
	Jobs         Runner
	Store        *Store
	Sealer       *secrets.Sealer
	GPUAvailable func(ctx context.Context) bool // nil means no GPU
	Capacity     Capacity                       // nil skips the capacity check
	Pool         string                         // pool for app containers and the template ("" = default)
	// Template overrides the app-runner template (tests use their own
	// names); zero means AppRunnerTemplate(Pool).
	Template containers.TemplateSpec
	Logger   *slog.Logger
	Now      func() time.Time
}

// Apps installs, updates and removes apps (SPEC §11.3, §11.4).
type Apps struct {
	o Options
}

// NewApps returns the apps service.
func NewApps(o Options) *Apps {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Apps{o: o}
}

// coded is a step error with a stable job error code and safe message.
type coded struct {
	code, msg string
	err       error
}

func (c coded) Error() string           { return c.msg + ": " + c.err.Error() }
func (c coded) Unwrap() error           { return c.err }
func (c coded) JobErrorCode() string    { return c.code }
func (c coded) JobErrorMessage() string { return c.msg }

// InstallRequest asks to install an app.
type InstallRequest struct {
	AppID    string
	Name     core.ContainerName
	Settings map[string]any
}

// App is an installed app with its live state.
type App struct {
	Name, AppID, Version string
	Manifest             *Manifest
	Settings             map[string]string // non-secret settings only
	URL                  string
	InstalledAt          time.Time
	UpdatedAt            time.Time

	State            arilxc.State
	IPv4             []string
	Health           string
	AvailableVersion string // the catalog's version ("" if gone from it)
	UpdateAvailable  bool
}

// appURL is the address of an app's first port on its container.
func appURL(m *Manifest, ip string) string {
	if len(m.Ports) == 0 || ip == "" {
		return ""
	}
	return "http://" + ip + ":" + strconv.Itoa(m.Ports[0].Internal) + "/"
}

// sealSettings seals secret values for storage.
func (s *Apps) sealSettings(name string, m *Manifest, values map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range values {
		if m.IsSecret(k) {
			v = s.o.Sealer.Seal(name, k, v)
		}
		out[k] = v
	}
	return out
}

// openSettings unseals stored settings.
func (s *Apps) openSettings(r record) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range r.Settings {
		if r.Manifest.IsSecret(k) {
			var err error
			if v, err = s.o.Sealer.Open(r.Name, k, v); err != nil {
				return nil, err
			}
		}
		out[k] = v
	}
	return out, nil
}

// useGPU decides whether an app container gets the GPU.
func (s *Apps) useGPU(ctx context.Context, m *Manifest) (bool, error) {
	have := s.o.GPUAvailable != nil && s.o.GPUAvailable(ctx)
	switch m.Resources.GPU {
	case GPURequired:
		if !have {
			return false, fmt.Errorf("%w: %s needs an NVIDIA GPU", containers.ErrGPUUnavailable, m.ID)
		}
		return true, nil
	case GPUOptional:
		return have, nil
	}
	return false, nil
}

// checkCapacity checks memory and disk for a new app (SPEC §11.3 step 1).
// Quotas are not reservations, so this only catches what cannot fit.
func (s *Apps) checkCapacity(ctx context.Context, m *Manifest) error {
	if s.o.Capacity == nil {
		return nil
	}
	mem, disk, err := s.o.Capacity(ctx, s.o.Pool)
	if err != nil {
		return err
	}
	if need := uint64(m.Resources.MemoryMB) << 20; need > mem {
		return fmt.Errorf("%w: %s needs %d MiB of memory; the host has %d MiB", ErrInsufficient, m.ID, m.Resources.MemoryMB, mem>>20)
	}
	if need := uint64(m.Resources.DiskGB) << 30; need > disk {
		return fmt.Errorf("%w: %s needs %d GiB of disk; the pool has %d GiB free", ErrInsufficient, m.ID, m.Resources.DiskGB, disk>>30)
	}
	return nil
}

// Install validates the request and submits the install job (SPEC §11.3):
// ensure_template → create_dataset → create_volumes → create_rootfs →
// record → start → write_units → pull → start_app → health → record_app.
// A failure removes the container and the volumes it created; volumes kept
// from an earlier install with the same name are kept again.
func (s *Apps) Install(ctx context.Context, req InstallRequest) (string, error) {
	entry, err := s.o.Catalog().Get(req.AppID)
	if err != nil {
		return "", err
	}
	m := entry.Manifest
	if req.Name.IsZero() {
		return "", fmt.Errorf("%w: name is required", containers.ErrInvalidRequest)
	}
	settings, err := ResolveSettings(m, req.Settings)
	if err != nil {
		return "", err
	}
	gpu, err := s.useGPU(ctx, m)
	if err != nil {
		return "", err
	}
	if err := s.checkCapacity(ctx, m); err != nil {
		return "", err
	}
	tpl := s.o.Template
	if tpl.Name.IsZero() {
		if tpl, err = AppRunnerTemplate(s.o.Pool); err != nil {
			return "", err
		}
	}
	name := req.Name
	base := &containers.Base{}
	var vols []containers.VolumeRequest
	for _, v := range m.Volumes {
		vn, err := core.ParseVolumeName(v.Name)
		if err != nil {
			return "", err
		}
		mp, err := core.ParseMountPath(VolumePath(v.Name))
		if err != nil {
			return "", err
		}
		vols = append(vols, containers.VolumeRequest{Name: vn, SizeGB: v.SizeGB, Path: mp})
	}
	create, err := s.o.Containers.CreateSteps(ctx, containers.CreateRequest{
		Name: name, Storage: s.o.Pool, GPU: gpu, Nesting: true, Autostart: true,
		Limits:      arilxc.Limits{Cores: m.Resources.Cores, MemoryMB: m.Resources.MemoryMB, DiskGB: m.Resources.DiskGB},
		Volumes:     vols,
		Description: m.Name["en"] + " " + m.Version,
		Base:        base,
		AppID:       m.ID,
	})
	if err != nil {
		return "", err
	}
	var ip string
	steps := []jobs.Step{s.o.Containers.EnsureTemplateStep(tpl, base)}
	steps = append(steps, create...)
	steps = append(steps,
		jobs.StepFunc{
			StepID: "start", StepLabel: "Starting container",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				if err := s.o.Backend.Start(ctx, name); err != nil {
					return err
				}
				info, err := s.o.Backend.Info(ctx, name)
				if err != nil {
					return err
				}
				if len(info.IPv4) == 0 {
					return arilxc.ErrNoNetwork
				}
				ip = info.IPv4[0]
				jc.Logf("Address %s", ip)
				return nil
			},
		},
		s.writeUnitsStep(name, m, settings, func() Target { return Target{Name: name.String(), IPv4: ip, GPU: gpu} }),
		s.pullStep(name, m),
		s.startAppStep(name, m, false),
		s.healthStep(name, m),
		jobs.StepFunc{
			StepID: "record_app", StepLabel: "Saving app",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				now := s.o.Now()
				url := appURL(m, ip)
				if url != "" {
					jc.Logf("%s is running at %s", m.Name["en"], url)
				}
				return s.o.Store.insert(ctx, record{
					Name: name.String(), AppID: m.ID, Version: m.Version, Manifest: m,
					Settings: s.sealSettings(name.String(), m, settings), URL: url, InstalledAt: now, UpdatedAt: now,
				})
			},
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Store.delete(ctx, name.String()) },
		},
	)
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindInstall, Target: name.String(), Steps: steps})
}

// exec runs a command in the app container and turns a non-zero exit into
// an error, logging the end of its output.
func (s *Apps) exec(ctx context.Context, jc *jobs.Ctx, name core.ContainerName, cmd []string, stdin []byte, d time.Duration) error {
	out, err := s.o.Containers.ExecWithTimeout(ctx, name, cmd, stdin, d)
	if err != nil {
		return err
	}
	if out.ExitCode != 0 {
		logTail(jc, out)
		return &containers.ExecError{Cmd: cmd[0], ExitCode: out.ExitCode}
	}
	return nil
}

func logTail(jc *jobs.Ctx, out arilxc.ExecOutput) {
	const keep = 20
	for _, stream := range [][]byte{out.Stdout, out.Stderr} {
		lines := splitLines(string(stream))
		if len(lines) > keep {
			lines = lines[len(lines)-keep:]
		}
		for _, l := range lines {
			jc.Logf("  %s", l)
		}
	}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			if i > start {
				out = append(out, s[start:i])
			}
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// writeUnitsStep writes the env files and Quadlet units into the container
// and reloads systemd. Files are written with dd from stdin (never echoed);
// env files are created 0600 first.
func (s *Apps) writeUnitsStep(name core.ContainerName, m *Manifest, settings map[string]string, target func() Target) jobs.Step {
	return jobs.StepFunc{
		StepID: "write_units", StepLabel: "Writing app configuration",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			files, err := RenderUnits(m, settings, target())
			if err != nil {
				return err
			}
			for _, dir := range []string{EnvDir, QuadletDir} {
				if err := s.exec(ctx, jc, name, []string{"install", "-d", "-m", "0755", dir}, nil, time.Minute); err != nil {
					return err
				}
			}
			for _, f := range files {
				mode := "0644"
				if f.Secret {
					mode = "0600"
				}
				if err := s.exec(ctx, jc, name, []string{"install", "-m", mode, "/dev/null", f.Path}, nil, time.Minute); err != nil {
					return err
				}
				if err := s.exec(ctx, jc, name, []string{"dd", "of=" + f.Path, "status=none"}, f.Content, time.Minute); err != nil {
					return err
				}
				jc.Logf("Wrote %s", f.Path)
			}
			return s.exec(ctx, jc, name, []string{"systemctl", "daemon-reload"}, nil, 2*time.Minute)
		},
	}
}

// pullStep pulls every image of the app (by digest).
func (s *Apps) pullStep(name core.ContainerName, m *Manifest) jobs.Step {
	return jobs.StepFunc{
		StepID: "pull", StepLabel: "Downloading app images",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			seen := map[string]bool{}
			for _, img := range m.Images() {
				if seen[img] {
					continue
				}
				seen[img] = true
				jc.Logf("Pulling %s (large images can take a while)", img)
				if err := s.exec(ctx, jc, name, []string{"podman", "pull", "--quiet", img}, nil, pullTimeout); err != nil {
					return coded{"image_pull_failed", "Downloading the app image failed", err}
				}
			}
			return nil
		},
	}
}

// startAppStep starts (or with restart, restarts) the app's services in
// order.
func (s *Apps) startAppStep(name core.ContainerName, m *Manifest, restart bool) jobs.Step {
	verb, label := "start", "Starting the app"
	if restart {
		verb, label = "restart", "Restarting the app"
	}
	return jobs.StepFunc{
		StepID: verb + "_app", StepLabel: label,
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			for _, svc := range m.RunServices() {
				unit := UnitName(svc.Name)
				jc.Logf("systemctl %s %s", verb, unit)
				if err := s.exec(ctx, jc, name, []string{"systemctl", verb, unit}, nil, startAppTimeout); err != nil {
					s.logUnit(ctx, jc, name, unit)
					return coded{"app_start_failed", "Starting the app failed", err}
				}
			}
			return nil
		},
	}
}

// logUnit writes the end of a unit's journal to the job log.
func (s *Apps) logUnit(ctx context.Context, jc *jobs.Ctx, name core.ContainerName, unit string) {
	out, err := s.o.Containers.ExecWithTimeout(ctx, name, []string{"journalctl", "-u", unit, "-n", "30", "--no-pager", "-o", "cat"}, nil, 30*time.Second)
	if err == nil {
		jc.Logf("Last lines of %s:", unit)
		logTail(jc, out)
	}
}

// checkHealth runs the manifest's HTTP check once inside the container.
func (s *Apps) checkHealth(ctx context.Context, name core.ContainerName, m *Manifest, d time.Duration) bool {
	secs := max(int(d.Seconds()), 1)
	out, err := s.o.Containers.ExecWithTimeout(ctx, name,
		[]string{"curl", "-fsS", "-o", "/dev/null", "--max-time", strconv.Itoa(secs), m.Health.HTTP}, nil, d+5*time.Second)
	return err == nil && out.ExitCode == 0
}

// waitHealthy polls the health check until it passes or the manifest's
// timeout (bounded by ctx) runs out.
func (s *Apps) waitHealthy(ctx context.Context, name core.ContainerName, m *Manifest) bool {
	deadline := time.Now().Add(time.Duration(m.Health.TimeoutS) * time.Second)
	for {
		if s.checkHealth(ctx, name, m, 5*time.Second) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(healthInterval):
		}
	}
}

// healthStep waits until the health check passes, up to health.timeout_s.
func (s *Apps) healthStep(name core.ContainerName, m *Manifest) jobs.Step {
	return jobs.StepFunc{
		StepID: "health", StepLabel: "Waiting for the app to be healthy",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			timeout := time.Duration(m.Health.TimeoutS) * time.Second
			jc.Logf("Checking %s (up to %s)", m.Health.HTTP, timeout)
			deadline := time.Now().Add(timeout)
			for {
				if s.checkHealth(ctx, name, m, 5*time.Second) {
					jc.Logf("Healthy")
					return nil
				}
				if time.Now().After(deadline) {
					for _, svc := range m.RunServices() {
						s.logUnit(ctx, jc, name, UnitName(svc.Name))
					}
					return coded{"app_unhealthy", "The app did not become healthy in time",
						fmt.Errorf("health check %s failed for %s", m.Health.HTTP, timeout)}
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(healthInterval):
				}
			}
		},
	}
}

// installed returns the record and container of an installed app.
func (s *Apps) installed(ctx context.Context, name core.ContainerName) (record, containers.Container, error) {
	if s.o.Jobs.Busy(name.String()) {
		return record{}, containers.Container{}, fmt.Errorf("%w: %s", jobs.ErrTargetBusy, name)
	}
	r, err := s.o.Store.get(ctx, name.String())
	if err != nil {
		return record{}, containers.Container{}, err
	}
	c, err := s.o.Containers.Get(ctx, name)
	if err != nil {
		return record{}, containers.Container{}, err
	}
	return r, c, nil
}

// storedSettings converts stored values back into typed input for m, keeping
// only settings m still has.
func storedSettings(m *Manifest, values map[string]string) map[string]any {
	in := map[string]any{}
	for _, st := range m.Settings {
		v, ok := values[st.Key]
		if !ok {
			continue
		}
		switch st.Type {
		case SettingBool:
			if b, err := strconv.ParseBool(v); err == nil {
				in[st.Key] = b
			}
		case SettingNumber:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				in[st.Key] = n
			}
		case SettingSelect:
			if slices.Contains(st.Options, v) {
				in[st.Key] = v
			}
		default:
			in[st.Key] = v
		}
	}
	return in
}

// Update submits the update job (SPEC §11.4): snapshot (container and
// volumes) → write_units → pull → restart_app → health → record_app. If any
// step after the snapshot fails, the snapshot is restored automatically
// and the app runs its previous version again; the job still fails, with
// the reason. The snapshot is kept after a successful update so the user
// can go back by hand.
func (s *Apps) Update(ctx context.Context, name core.ContainerName) (string, error) {
	r, c, err := s.installed(ctx, name)
	if err != nil {
		return "", err
	}
	entry, err := s.o.Catalog().Get(r.AppID)
	if err != nil {
		return "", err
	}
	m := entry.Manifest
	if CompareVersions(m.Version, r.Version) <= 0 {
		return "", fmt.Errorf("%w: %s is at %s", ErrUpToDate, name, r.Version)
	}
	if c.State != arilxc.StateRunning {
		return "", fmt.Errorf("%w: start %s before updating it", arilxc.ErrWrongState, name)
	}
	if !sameVolumes(r.Manifest, m) {
		return "", fmt.Errorf("%w: %s %s changes the app's volumes", ErrNotImplemented, m.ID, m.Version)
	}
	old, err := s.openSettings(r)
	if err != nil {
		return "", err
	}
	settings, err := ResolveSettings(m, storedSettings(m, old))
	if err != nil {
		return "", err
	}
	gpu := c.GPU
	if m.Resources.GPU == GPURequired && !gpu {
		return "", fmt.Errorf("%w: %s %s needs a GPU", containers.ErrGPUUnavailable, m.ID, m.Version)
	}
	ip := ""
	if len(c.IPv4) > 0 {
		ip = c.IPv4[0]
	}
	pool := c.Storage
	snap, err := core.ParseSnapshotName("arilbox-update-" + s.o.Now().Format("20060102-150405"))
	if err != nil {
		return "", err
	}
	steps := []jobs.Step{
		jobs.StepFunc{
			StepID: "snapshot", StepLabel: "Taking a snapshot",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				jc.Logf("Snapshot %s of the container and its volumes (version %s)", snap, r.Version)
				return s.o.Storage.CreateSnapshot(ctx, pool, name, snap, true)
			},
			// The automatic rollback: back to the snapshot and running again.
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
				jc.Logf("Update failed: restoring snapshot %s (version %s)", snap, r.Version)
				if err := s.o.Backend.Stop(ctx, name, 30*time.Second); err != nil && !errors.Is(err, arilxc.ErrWrongState) {
					if kerr := s.o.Backend.Kill(ctx, name); kerr != nil && !errors.Is(kerr, arilxc.ErrWrongState) {
						return errors.Join(err, kerr)
					}
				}
				if err := s.o.Storage.Rollback(ctx, pool, name, snap, false); err != nil {
					return err
				}
				if err := s.o.Backend.Start(ctx, name); err != nil && !errors.Is(err, arilxc.ErrNoNetwork) {
					return err
				}
				if s.waitHealthy(ctx, name, r.Manifest) {
					jc.Logf("Restored: %s runs version %s again and is healthy", name, r.Version)
				} else {
					jc.Logf("Restored %s to version %s, but it is not healthy yet", name, r.Version)
				}
				return nil
			},
		},
		s.writeUnitsStep(name, m, settings, func() Target { return Target{Name: name.String(), IPv4: ip, GPU: gpu} }),
		s.pullStep(name, m),
		s.startAppStep(name, m, true),
		s.healthStep(name, m),
		jobs.StepFunc{
			StepID: "record_app", StepLabel: "Saving app",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				nr := r
				nr.Version, nr.Manifest, nr.URL, nr.UpdatedAt = m.Version, m, appURL(m, ip), s.o.Now()
				nr.Settings = s.sealSettings(name.String(), m, settings)
				jc.Logf("Updated %s from %s to %s", name, r.Version, m.Version)
				return s.o.Store.update(ctx, nr)
			},
		},
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindUpdate, Target: name.String(), Steps: steps})
}

// sameVolumes reports whether two manifests declare the same volumes.
func sameVolumes(a, b *Manifest) bool {
	names := func(m *Manifest) []string {
		var out []string
		for _, v := range m.Volumes {
			out = append(out, v.Name)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(names(a), names(b))
}

// Uninstall submits the uninstall job: the container goes (forced), with
// its volumes unless keepData. The app record goes with the container
// record.
func (s *Apps) Uninstall(ctx context.Context, name core.ContainerName, keepData bool) (string, error) {
	if _, _, err := s.installed(ctx, name); err != nil {
		return "", err
	}
	steps, err := s.o.Containers.DeleteSteps(ctx, name, true, keepData)
	if err != nil {
		return "", err
	}
	steps = append(steps, jobs.StepFunc{
		StepID: "forget_app", StepLabel: "Removing app record",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Store.delete(ctx, name.String()) },
	})
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindUninstall, Target: name.String(), Steps: steps})
}

// Get returns one installed app with its live state and health.
func (s *Apps) Get(ctx context.Context, name core.ContainerName) (App, error) {
	r, err := s.o.Store.get(ctx, name.String())
	if err != nil {
		return App{}, err
	}
	return s.toApp(ctx, r), nil
}

// List returns installed apps with live state; health is checked in
// parallel, each bounded to a few seconds.
func (s *Apps) List(ctx context.Context) ([]App, error) {
	recs, err := s.o.Store.list(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]App, len(recs))
	var wg sync.WaitGroup
	for i, r := range recs {
		wg.Go(func() { out[i] = s.toApp(ctx, r) })
	}
	wg.Wait()
	return out, nil
}

func (s *Apps) toApp(ctx context.Context, r record) App {
	a := App{
		Name: r.Name, AppID: r.AppID, Version: r.Version, Manifest: r.Manifest, URL: r.URL,
		InstalledAt: r.InstalledAt, UpdatedAt: r.UpdatedAt, Health: HealthUnknown, IPv4: []string{},
		Settings: map[string]string{},
	}
	for _, k := range slices.Sorted(maps.Keys(r.Settings)) {
		if !r.Manifest.IsSecret(k) {
			a.Settings[k] = r.Settings[k]
		}
	}
	if e, err := s.o.Catalog().Get(r.AppID); err == nil {
		a.AvailableVersion = e.Manifest.Version
		a.UpdateAvailable = CompareVersions(e.Manifest.Version, r.Version) > 0
	}
	name, err := core.ParseContainerName(r.Name)
	if err != nil {
		return a
	}
	c, err := s.o.Containers.Get(ctx, name)
	if err != nil {
		a.State = arilxc.StateError
		return a
	}
	a.State, a.IPv4 = c.State, c.IPv4
	switch {
	case c.State != arilxc.StateRunning:
		a.Health = HealthStopped
	case s.o.Jobs.Busy(r.Name):
		a.Health = HealthUnknown
	case s.checkHealth(ctx, name, r.Manifest, listHealthLimit):
		a.Health = HealthHealthy
	default:
		a.Health = HealthUnhealthy
	}
	if len(c.IPv4) > 0 {
		a.URL = appURL(r.Manifest, c.IPv4[0])
	}
	return a
}
