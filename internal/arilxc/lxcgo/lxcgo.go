// Package lxcgo implements arilxc.ContainerBackend with the official go-lxc
// bindings. It is the only cgo code in Arilbox and is imported only by
// cmd/arilboxd (and integration tests).
//
// go-lxc calls block and cannot be interrupted, so every method checks ctx
// before each call and derives liblxc's own timeouts from the ctx deadline;
// no call is ever run in a goroutine just to abandon it.
//
// Root filesystems: Create always uses LXC's "dir" backend at the default
// <lxcpath>/<name>/rootfs. For ZFS pools the storage layer mounts the
// container's dataset there first. BackendStoreSpecs is deliberately never
// used: go-lxc's buildBdevSpecs frees its C strings before Create uses them.
package lxcgo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	lxc "github.com/lxc/go-lxc"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
)

// Options configures the backend.
type Options struct {
	LXCPath string // default lxc.DefaultConfigPath()
	LogDir  string // per-container logs: <LogDir>/<name>.log
	Bridge  string // managed bridge every container attaches to
	Logger  *slog.Logger
	// IPTimeout bounds waiting for an IPv4 address after start (default 60s).
	IPTimeout time.Duration
}

// Backend is the go-lxc ContainerBackend.
type Backend struct {
	lxcPath   string
	logDir    string
	bridge    string
	log       *slog.Logger
	ipTimeout time.Duration
}

var _ arilxc.ContainerBackend = (*Backend)(nil)

// helperPath returns PATH with the system directories liblxc's helpers live
// in (apparmor_parser, newuidmap/newgidmap, the download template's tools)
// first, so root-run helpers are never resolved from user directories,
// followed by the other absolute entries of cur without duplicates.
func helperPath(cur string) string {
	out := []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}
	for _, d := range filepath.SplitList(cur) {
		if d != "" && filepath.IsAbs(d) && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return strings.Join(out, string(filepath.ListSeparator))
}

// New returns a Backend. It creates the log directory and sets the process
// PATH via helperPath: liblxc runs its helpers through PATH, and a PATH
// without /usr/sbin (e.g. a user's PATH passed through sudo) makes start fail
// with "apparmor_parser not available".
func New(opts Options) (*Backend, error) {
	if opts.LXCPath == "" {
		opts.LXCPath = lxc.DefaultConfigPath()
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.IPTimeout <= 0 {
		opts.IPTimeout = 60 * time.Second
	}
	if !filepath.IsAbs(opts.LogDir) {
		return nil, fmt.Errorf("lxcgo: log dir must be absolute, got %q", opts.LogDir)
	}
	if err := os.MkdirAll(opts.LogDir, 0o750); err != nil {
		return nil, fmt.Errorf("lxcgo: create log dir: %w", err)
	}
	if err := os.Setenv("PATH", helperPath(os.Getenv("PATH"))); err != nil {
		return nil, fmt.Errorf("lxcgo: set PATH: %w", err)
	}
	return &Backend{
		lxcPath:   filepath.Clean(opts.LXCPath),
		logDir:    filepath.Clean(opts.LogDir),
		bridge:    opts.Bridge,
		log:       opts.Logger,
		ipTimeout: opts.IPTimeout,
	}, nil
}

// LXCPath returns the LXC container directory in use.
func (b *Backend) LXCPath() string { return b.lxcPath }

// RootfsPath returns where a container's root filesystem lives. The storage
// layer mounts the container dataset here before Create.
func (b *Backend) RootfsPath(name core.ContainerName) string {
	return filepath.Join(b.lxcPath, name.String(), "rootfs")
}

// LogPath returns the container's LXC log file.
func (b *Backend) LogPath(name core.ContainerName) string {
	return filepath.Join(b.logDir, name.String()+".log")
}

// open returns a handle the caller must Release. defined=false is not an
// error here; callers decide.
func (b *Backend) open(ctx context.Context, name core.ContainerName) (*lxc.Container, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if name.IsZero() {
		return nil, fmt.Errorf("%w: empty container name", core.ErrInvalidName)
	}
	c, err := lxc.NewContainer(name.String(), b.lxcPath)
	if err != nil {
		return nil, fmt.Errorf("open container %s: %w", name, err)
	}
	return c, nil
}

func release(c *lxc.Container) { _ = c.Release() }

// openDefined is open plus ErrNotFound when the container doesn't exist.
func (b *Backend) openDefined(ctx context.Context, name core.ContainerName) (*lxc.Container, error) {
	c, err := b.open(ctx, name)
	if err != nil {
		return nil, err
	}
	if !c.Defined() {
		release(c)
		return nil, fmt.Errorf("%w: %s", arilxc.ErrNotFound, name)
	}
	return c, nil
}

func mapState(s lxc.State) arilxc.State {
	switch s {
	case lxc.STOPPED:
		return arilxc.StateStopped
	case lxc.STARTING:
		return arilxc.StateStarting
	case lxc.RUNNING, lxc.THAWED:
		return arilxc.StateRunning
	case lxc.STOPPING:
		return arilxc.StateStopping
	case lxc.FROZEN, lxc.FREEZING:
		return arilxc.StateFrozen
	default:
		return arilxc.StateError
	}
}

// List returns every container defined in the LXC path, including ones
// Arilbox does not manage; callers filter.
func (b *Backend) List(ctx context.Context) ([]arilxc.ContainerInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	names := lxc.DefinedContainerNames(b.lxcPath)
	slices.Sort(names)
	out := make([]arilxc.ContainerInfo, 0, len(names))
	for _, n := range names {
		name, err := core.ParseContainerName(n)
		if err != nil {
			continue // not a name Arilbox could have created
		}
		info, err := b.Info(ctx, name)
		if errors.Is(err, arilxc.ErrNotFound) {
			continue // destroyed meanwhile
		}
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}

// Info returns the runtime state of one container. Metadata (created_at,
// template, gpu, app_id) is not known to LXC and is left zero.
func (b *Backend) Info(ctx context.Context, name core.ContainerName) (arilxc.ContainerInfo, error) {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return arilxc.ContainerInfo{}, err
	}
	defer release(c)
	info := arilxc.ContainerInfo{
		Name:  name.String(),
		State: mapState(c.State()),
		IPv4:  []string{},
		IPv6:  []string{},
	}
	if info.State == arilxc.StateRunning || info.State == arilxc.StateFrozen {
		info.PID = c.InitPid()
		if ips, err := c.IPv4Address("eth0"); err == nil {
			info.IPv4 = ips
		}
		if ips, err := c.IPv6Address("eth0"); err == nil {
			info.IPv6 = slices.DeleteFunc(ips, func(s string) bool { return strings.HasPrefix(s, "fe80:") })
		}
		info.CPUUsageNs = cpuUsageNs(c.CgroupItem("cpu.stat"))
		if v := c.CgroupItem("memory.current"); len(v) == 1 {
			info.MemoryBytes, _ = strconv.ParseUint(strings.TrimSpace(v[0]), 10, 64)
		}
	}
	return info, nil
}

// cpuUsageNs extracts usage_usec from cgroup2 cpu.stat lines.
func cpuUsageNs(lines []string) uint64 {
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "usage_usec "); ok {
			usec, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			if err == nil {
				return usec * 1000
			}
		}
	}
	return 0
}

func lxcArch() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64", nil
	case "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("%w: architecture %s", arilxc.ErrUnsupported, runtime.GOARCH)
}

// Create defines the container and unpacks the template into
// RootfsPath(name), which must already exist (the storage layer's job). The
// rendered config, including the ID mapping, is set before the root
// filesystem is created so files are unpacked with shifted ownership.
// On failure, anything LXC left behind is destroyed.
//
// With spec.Prepared the root filesystem is already populated (a template
// clone): the config is written as the download template would leave it
// (our items, then the distro's includes and lxc.arch) and nothing runs.
func (b *Backend) Create(ctx context.Context, spec arilxc.CreateSpec) (err error) {
	var tpl arilxc.Template
	if spec.Prepared != nil {
		if err := arilxc.ValidateDistroConfig(*spec.Prepared); err != nil {
			return err
		}
	} else if tpl, err = arilxc.ParseTemplate(spec.Template.Distro, spec.Template.Release); err != nil {
		return err
	}
	arch, err := lxcArch()
	if err != nil {
		return err
	}
	bridge := spec.Network.Bridge
	if bridge == "" {
		bridge = b.bridge
	}
	items, err := arilxc.RenderConfig(arilxc.ContainerConfig{
		Name:      spec.Name,
		Limits:    spec.Limits,
		Bridge:    bridge,
		Autostart: spec.Autostart,
		LogFile:   b.LogPath(spec.Name),
		Nesting:   spec.Nesting,
		GPU:       spec.GPU,
		GPUs:      spec.GPUs,
		Mounts:    spec.Mounts,
	})
	if err != nil {
		return err
	}

	c, err := b.open(ctx, spec.Name)
	if err != nil {
		return err
	}
	defer release(c)
	if c.Defined() {
		return fmt.Errorf("%w: %s", arilxc.ErrExists, spec.Name)
	}
	if st, statErr := os.Stat(b.RootfsPath(spec.Name)); statErr != nil || !st.IsDir() {
		return fmt.Errorf("create %s: root filesystem directory %s not prepared", spec.Name, b.RootfsPath(spec.Name))
	}

	// liblxc pre-loads /etc/lxc/default.conf into every new handle. Clear it:
	// list keys such as lxc.idmap would otherwise be appended twice, and
	// duplicate idmap ranges make the user namespace setup fail.
	c.ClearConfig()
	for _, it := range items {
		if err := c.SetConfigItem(it.Key, it.Value); err != nil {
			return fmt.Errorf("create %s: set %s: %w", spec.Name, it.Key, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if spec.Prepared != nil {
		b.log.InfoContext(ctx, "defining container on a prepared root filesystem", slog.String("name", spec.Name.String()))
		extra := []arilxc.ConfigItem{{Key: "lxc.rootfs.path", Value: "dir:" + b.RootfsPath(spec.Name)}}
		for _, inc := range spec.Prepared.Includes {
			extra = append(extra, arilxc.ConfigItem{Key: "lxc.include", Value: inc})
		}
		extra = append(extra, arilxc.ConfigItem{Key: "lxc.arch", Value: spec.Prepared.Arch})
		for _, it := range extra {
			if err := c.SetConfigItem(it.Key, it.Value); err != nil {
				return fmt.Errorf("create %s: set %s: %w", spec.Name, it.Key, err)
			}
		}
		if err := c.SaveConfigFile(c.ConfigFileName()); err != nil {
			return fmt.Errorf("create %s: save config: %w", spec.Name, err)
		}
		return b.verifyConfig(ctx, spec.Name, spec.Nesting)
	}

	b.log.InfoContext(ctx, "creating container", slog.String("name", spec.Name.String()), slog.String("template", tpl.String()))
	if err := c.Create(lxc.TemplateOptions{
		Template: "download",
		Distro:   tpl.Distro,
		Release:  tpl.ImageRelease(),
		Arch:     arch,
		Backend:  lxc.Directory,
	}); err != nil {
		return fmt.Errorf("create %s: %w: %w", spec.Name, arilxc.ErrTemplateDownload, err)
	}
	return b.verifyConfig(ctx, spec.Name, spec.Nesting)
}

// DistroConfig reads the lxc.include lines (from the saved file, since
// liblxc expands them on load) and lxc.arch of a defined container.
func (b *Backend) DistroConfig(ctx context.Context, name core.ContainerName) (arilxc.DistroConfig, error) {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return arilxc.DistroConfig{}, err
	}
	defer release(c)
	data, err := os.ReadFile(c.ConfigFileName())
	if err != nil {
		return arilxc.DistroConfig{}, fmt.Errorf("distro config of %s: %w", name, err)
	}
	d := arilxc.DistroConfig{Includes: arilxc.ConfigIncludes(data)}
	if v := c.ConfigItem("lxc.arch"); len(v) == 1 {
		d.Arch = strings.TrimSpace(v[0])
	}
	if err := arilxc.ValidateDistroConfig(d); err != nil {
		return arilxc.DistroConfig{}, fmt.Errorf("distro config of %s: %w", name, err)
	}
	return d, nil
}

// verifyConfig re-reads the saved config with a fresh handle and checks the
// security-relevant items survived (the template appends its own lines).
func (b *Backend) verifyConfig(ctx context.Context, name core.ContainerName, nesting bool) error {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	data, err := os.ReadFile(c.ConfigFileName())
	if err != nil {
		return fmt.Errorf("create %s: read config: %w", name, err)
	}
	if err := arilxc.CheckIncludes(arilxc.ConfigIncludes(data)); err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	want := map[string][]string{
		"lxc.idmap":                  {"u 0 100000 65536", "g 0 100000 65536"},
		"lxc.apparmor.profile":       {"generated"},
		"lxc.apparmor.allow_nesting": {arilxc.NestingValue(nesting)},
	}
	for key, values := range want {
		if got := c.ConfigItem(key); !slices.Equal(got, values) {
			return fmt.Errorf("create %s: %w: %s is %q after create, want %q", name, arilxc.ErrInvalidConfig, key, got, values)
		}
	}
	return nil
}

// Start starts a stopped container, waits for RUNNING and then for an IPv4
// address on eth0. If no address arrives in time it returns ErrNoNetwork
// (the container keeps running).
func (b *Backend) Start(ctx context.Context, name core.ContainerName) error {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	if st := mapState(c.State()); st != arilxc.StateStopped {
		return fmt.Errorf("%w: cannot start %s while %s", arilxc.ErrWrongState, name, st)
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("start %s: %w", name, err)
	}
	if !c.Wait(lxc.RUNNING, boundedTimeout(ctx, 30*time.Second)) {
		return fmt.Errorf("start %s: did not reach RUNNING (state %s)", name, c.State())
	}
	return b.waitIPv4(ctx, c, name)
}

func (b *Backend) waitIPv4(ctx context.Context, c *lxc.Container, name core.ContainerName) error {
	deadline := time.Now().Add(boundedTimeout(ctx, b.ipTimeout))
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		if ips, err := c.IPv4Address("eth0"); err == nil && len(ips) > 0 {
			return nil
		}
		if !c.Running() {
			return fmt.Errorf("start %s: container stopped while waiting for network", name)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("start %s: %w after %s", name, arilxc.ErrNoNetwork, b.ipTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// boundedTimeout returns d, or less if ctx's deadline is sooner (min 1s).
func boundedTimeout(ctx context.Context, d time.Duration) time.Duration {
	if dl, ok := ctx.Deadline(); ok {
		if left := time.Until(dl); left < d {
			d = max(left, time.Second)
		}
	}
	return d
}

// Stop shuts the container down gracefully within timeout (bounded by ctx),
// then forces it off. Stopping a stopped container succeeds.
func (b *Backend) Stop(ctx context.Context, name core.ContainerName, timeout time.Duration) error {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	if mapState(c.State()) == arilxc.StateStopped {
		return nil
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if err := c.Shutdown(boundedTimeout(ctx, timeout)); err == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b.log.WarnContext(ctx, "graceful shutdown timed out; forcing stop", slog.String("name", name.String()))
	return b.forceStop(c, name)
}

// Kill force-stops the container. Killing a stopped container succeeds.
func (b *Backend) Kill(ctx context.Context, name core.ContainerName) error {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	if mapState(c.State()) == arilxc.StateStopped {
		return nil
	}
	return b.forceStop(c, name)
}

func (b *Backend) forceStop(c *lxc.Container, name core.ContainerName) error {
	if err := c.Stop(); err != nil && !errors.Is(err, lxc.ErrNotRunning) {
		return fmt.Errorf("stop %s: %w", name, err)
	}
	if !c.Wait(lxc.STOPPED, 30*time.Second) {
		return fmt.Errorf("stop %s: still %s after forced stop", name, c.State())
	}
	return nil
}

// Destroy removes a stopped container's LXC definition and root filesystem
// directory. For ZFS pools, the storage layer destroys the dataset first.
func (b *Backend) Destroy(ctx context.Context, name core.ContainerName) error {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	if st := mapState(c.State()); st != arilxc.StateStopped {
		return fmt.Errorf("%w: cannot destroy %s while %s", arilxc.ErrWrongState, name, st)
	}
	if err := c.Destroy(); err != nil {
		return fmt.Errorf("destroy %s: %w", name, err)
	}
	return nil
}

// SetLimits applies limits to the running container's cgroup (if running)
// and saves them in its config. Live changes come first: if the kernel
// refuses one, the saved config stays as it was.
func (b *Backend) SetLimits(ctx context.Context, name core.ContainerName, limits arilxc.Limits) error {
	items, err := arilxc.LimitItems(limits)
	if err != nil {
		return err
	}
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	if mapState(c.State()) == arilxc.StateRunning {
		for _, it := range items {
			key := strings.TrimPrefix(it.Key, "lxc.cgroup2.")
			if err := c.SetCgroupItem(key, it.Value); err != nil {
				return fmt.Errorf("set %s=%s on %s: %w", key, it.Value, name, err)
			}
		}
	}
	return b.saveItems(c, name, items)
}

// SetAutostart sets lxc.start.auto in the container's config.
func (b *Backend) SetAutostart(ctx context.Context, name core.ContainerName, autostart bool) error {
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return err
	}
	defer release(c)
	v := "0"
	if autostart {
		v = "1"
	}
	return b.saveItems(c, name, []arilxc.ConfigItem{{Key: "lxc.start.auto", Value: v}})
}

// saveItems replaces each key's value in the config and writes the file.
func (b *Backend) saveItems(c *lxc.Container, name core.ContainerName, items []arilxc.ConfigItem) error {
	for _, it := range items {
		// Clearing first keeps one line per key (cgroup keys would append).
		_ = c.ClearConfigItem(it.Key)
		if err := c.SetConfigItem(it.Key, it.Value); err != nil {
			return fmt.Errorf("set %s on %s: %w", it.Key, name, err)
		}
	}
	if err := c.SaveConfigFile(c.ConfigFileName()); err != nil {
		return fmt.Errorf("save config of %s: %w", name, err)
	}
	return nil
}

// maxExecOutput caps captured stdout and stderr of Exec, each.
const maxExecOutput = 1 << 20

// Exec runs cmd (a fixed argument list, never a shell string) inside a running
// container as root with a clean environment and waits for it. liblxc cannot
// cancel an attached process, so callers must only run commands that end on
// their own (e.g. with their own timeout flag).
func (b *Backend) Exec(ctx context.Context, name core.ContainerName, cmd []string, stdin []byte) (arilxc.ExecOutput, error) {
	if len(cmd) == 0 {
		return arilxc.ExecOutput{}, fmt.Errorf("exec: empty command")
	}
	if len(stdin) > arilxc.MaxExecStdin {
		return arilxc.ExecOutput{}, fmt.Errorf("exec: stdin is larger than %d bytes", arilxc.MaxExecStdin)
	}
	c, err := b.openDefined(ctx, name)
	if err != nil {
		return arilxc.ExecOutput{}, err
	}
	defer release(c)
	if mapState(c.State()) != arilxc.StateRunning {
		return arilxc.ExecOutput{}, fmt.Errorf("%w: %s is not running", arilxc.ErrWrongState, name)
	}

	in, err := os.Open(os.DevNull)
	if err != nil {
		return arilxc.ExecOutput{}, fmt.Errorf("exec: %w", err)
	}
	defer func() { _ = in.Close() }()
	var inW *os.File
	if stdin != nil {
		_ = in.Close()
		if in, inW, err = os.Pipe(); err != nil {
			return arilxc.ExecOutput{}, fmt.Errorf("exec: %w", err)
		}
	}
	closeInW := func() {
		if inW != nil {
			_ = inW.Close()
		}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeInW()
		return arilxc.ExecOutput{}, fmt.Errorf("exec: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeInW()
		_ = outR.Close()
		_ = outW.Close()
		return arilxc.ExecOutput{}, fmt.Errorf("exec: %w", err)
	}
	var wg sync.WaitGroup
	var stdout, stderr []byte
	readAll := func(r *os.File, dst *[]byte) {
		defer func() { _ = r.Close() }()
		b, _ := io.ReadAll(io.LimitReader(r, maxExecOutput))
		_, _ = io.Copy(io.Discard, r) // drain so the command never blocks
		*dst = b
	}
	wg.Go(func() { readAll(outR, &stdout) })
	wg.Go(func() { readAll(errR, &stderr) })
	if inW != nil {
		// Write stdin, then close so the command sees EOF. A command that
		// exits early makes the write fail with EPIPE, which is fine.
		wg.Go(func() {
			defer func() { _ = inW.Close() }()
			_, _ = inW.Write(stdin)
		})
	}

	opts := lxc.DefaultAttachOptions
	opts.ClearEnv = true
	opts.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	opts.StdinFd = in.Fd()
	opts.StdoutFd = outW.Fd()
	opts.StderrFd = errW.Fd()
	status, runErr := c.RunCommandStatus(slices.Clone(cmd), opts)
	// Close our read end of stdin: a command that exited without reading
	// all of it then makes the writer fail with EPIPE instead of blocking.
	_ = in.Close()
	_ = outW.Close()
	_ = errW.Close()
	wg.Wait()
	if runErr != nil {
		return arilxc.ExecOutput{}, fmt.Errorf("exec in %s: %w", name, runErr)
	}
	return arilxc.ExecOutput{Stdout: stdout, Stderr: stderr, ExitCode: exitCode(status)}, nil
}

// exitCode decodes a raw waitpid status: the exit code, or 128+signal.
func exitCode(status int) int {
	if sig := status & 0x7f; sig != 0 {
		return 128 + sig
	}
	return (status >> 8) & 0xff
}

// LogTail returns up to n trailing lines of the container's LXC log, for job
// logs when create or start fails.
func (b *Backend) LogTail(name core.ContainerName, n int) []string {
	f, err := os.Open(b.LogPath(name))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	const maxRead = 64 << 10
	if st, err := f.Stat(); err == nil && st.Size() > maxRead {
		_, _ = f.Seek(-maxRead, io.SeekEnd)
	}
	data, _ := io.ReadAll(io.LimitReader(f, maxRead))
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}
