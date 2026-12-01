package arilxc

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pixelmavenai/arilbox/internal/core"
)

// More errors for configuration and templates.
var (
	// ErrInvalidConfig means a config value failed validation before rendering.
	ErrInvalidConfig = errors.New("invalid container configuration")
	// ErrInvalidTemplate means the template is not on the allowed list.
	ErrInvalidTemplate = errors.New("template not allowed")
	// ErrInvalidLimits means a resource limit is out of range.
	ErrInvalidLimits = errors.New("invalid resource limits")
	// ErrNotImplemented means a requested feature belongs to a later milestone.
	ErrNotImplemented = errors.New("not implemented yet")
	// ErrForbiddenInclude means the template wrote an lxc.include outside
	// /usr/share/lxc/config.
	ErrForbiddenInclude = errors.New("forbidden lxc.include")
)

// ID mapping for unprivileged containers (SPEC §5.3). Fixed in v1.
const (
	idmapHostStart = ContainerRootHostID
	idmapCount     = 65536
	cpuPeriod      = 100000
	// ContainerRootHostID is the host uid and gid of root inside every
	// container (the start of the lxc.idmap range). Volume roots are
	// handed to it so the container can use them.
	ContainerRootHostID = 100000
	// DefaultPidsMax applies when Limits.PidsMax is zero (SPEC §5.4).
	DefaultPidsMax = 4096
	// IncludeDir is the only directory lxc.include may point into: the
	// distro common/userns configs shipped by LXC itself (SPEC §5.3).
	IncludeDir = "/usr/share/lxc/config"
)

// Limit bounds.
const (
	maxCores    = 1024
	minMemoryMB = 64
	maxMemoryMB = 16 << 20 // 16 TiB
	// MaxDiskGB bounds disk quotas and volume sizes (1 PiB).
	MaxDiskGB = 1 << 20
	minPids   = 16
	maxPids   = 4194304
)

// allowedTemplates is the template allow-list (SPEC §5.5).
var allowedTemplates = []Template{
	{Distro: "debian", Release: "13"},
	{Distro: "ubuntu", Release: "24.04"},
	{Distro: "almalinux", Release: "10"},
	{Distro: "alpine", Release: "edge"},
}

// AllowedTemplates returns the templates containers can be created from.
func AllowedTemplates() []Template { return append([]Template(nil), allowedTemplates...) }

// ParseTemplate returns the template if it is on the allow-list.
func ParseTemplate(distro, release string) (Template, error) {
	for _, t := range allowedTemplates {
		if t.Distro == distro && t.Release == release {
			return t, nil
		}
	}
	return Template{}, fmt.Errorf("%w: %s/%s", ErrInvalidTemplate, distro, release)
}

// ValidateLimits checks every limit is in range. Zero means unlimited
// (PidsMax zero means DefaultPidsMax).
func ValidateLimits(l Limits) error {
	var errs []error
	check := func(ok bool, format string, args ...any) {
		if !ok {
			errs = append(errs, fmt.Errorf("%w: "+format, append([]any{ErrInvalidLimits}, args...)...))
		}
	}
	check(l.Cores >= 0 && l.Cores <= maxCores, "cores must be 0-%d", maxCores)
	check(l.MemoryMB == 0 || (l.MemoryMB >= minMemoryMB && l.MemoryMB <= maxMemoryMB),
		"memory_mb must be 0 or %d-%d", minMemoryMB, maxMemoryMB)
	check(l.SwapMB >= 0 && l.SwapMB <= maxMemoryMB, "swap_mb must be 0-%d", maxMemoryMB)
	check(l.DiskGB >= 0 && l.DiskGB <= MaxDiskGB, "disk_gb must be 0-%d", MaxDiskGB)
	check(l.PidsMax == 0 || (l.PidsMax >= minPids && l.PidsMax <= maxPids), "pids_max must be 0 or %d-%d", minPids, maxPids)
	return errors.Join(errs...)
}

// ConfigItem is one LXC config key/value pair.
type ConfigItem struct {
	Key   string
	Value string
}

// ContainerConfig is everything RenderConfig needs. All values come from
// validated types or daemon configuration, never raw request text.
type ContainerConfig struct {
	Name    core.ContainerName
	Limits  Limits
	Bridge  string // from daemon config (validated there)
	LogFile string // absolute path chosen by the daemon
	Nesting bool   // allow nested containers (Podman inside, SPEC §5.3)
	GPU     bool   // NVIDIA hook (SPEC §10)
	GPUs    []int  // GPU indices for NVIDIA_VISIBLE_DEVICES; empty means all
	Mounts  []Mount
}

// NVIDIAHook is the LXC mount hook that injects the host's NVIDIA driver
// libraries and device nodes (SPEC §10). It ships with the lxc package.
const NVIDIAHook = "/usr/share/lxc/hooks/nvidia"

// maxGPUIndex bounds GPU indices in GPUs.
const maxGPUIndex = 63

// ValidateGPUs checks GPU indices: each 0-63, no duplicates.
func ValidateGPUs(gpus []int) error {
	seen := map[int]bool{}
	for _, g := range gpus {
		if g < 0 || g > maxGPUIndex {
			return fmt.Errorf("%w: GPU index %d out of range 0-%d", ErrInvalidConfig, g, maxGPUIndex)
		}
		if seen[g] {
			return fmt.Errorf("%w: GPU index %d listed twice", ErrInvalidConfig, g)
		}
		seen[g] = true
	}
	return nil
}

// visibleDevices renders NVIDIA_VISIBLE_DEVICES: "all", or the sorted indices.
func visibleDevices(gpus []int) string {
	if len(gpus) == 0 {
		return "all"
	}
	sorted := slices.Clone(gpus)
	slices.Sort(sorted)
	parts := make([]string, len(sorted))
	for i, g := range sorted {
		parts[i] = strconv.Itoa(g)
	}
	return strings.Join(parts, ",")
}

// NestingValue is the lxc.apparmor.allow_nesting value for nesting.
func NestingValue(nesting bool) string {
	if nesting {
		return "1"
	}
	return "0"
}

// Mount bind-mounts a host directory (a data volume) into the container.
type Mount struct {
	HostPath string         // absolute, clean, chosen by the daemon
	Path     core.MountPath // inside the container
}

// LimitItems renders the cgroup v2 limit items of l (SPEC §5.4). They are
// used at create time and when limits change.
func LimitItems(l Limits) ([]ConfigItem, error) {
	if err := ValidateLimits(l); err != nil {
		return nil, err
	}
	memory := "max"
	if l.MemoryMB > 0 {
		memory = mbToBytes(l.MemoryMB)
	}
	cpu := "max " + strconv.Itoa(cpuPeriod)
	if l.Cores > 0 {
		cpu = strconv.Itoa(l.Cores*cpuPeriod) + " " + strconv.Itoa(cpuPeriod)
	}
	pids := l.PidsMax
	if pids == 0 {
		pids = DefaultPidsMax
	}
	return []ConfigItem{
		{"lxc.cgroup2.memory.max", memory},
		{"lxc.cgroup2.memory.swap.max", mbToBytes(l.SwapMB)},
		{"lxc.cgroup2.cpu.max", cpu},
		{"lxc.cgroup2.pids.max", strconv.Itoa(pids)},
	}, nil
}

// mountEntry renders an lxc.mount.entry for m. Neither path may contain
// whitespace (the entry is fstab-formatted); the in-container path is
// relative to the rootfs, as LXC expects.
func mountEntry(m Mount) (string, error) {
	if !filepath.IsAbs(m.HostPath) || filepath.Clean(m.HostPath) != m.HostPath || strings.ContainsAny(m.HostPath, " \t\n\r\x00,#") {
		return "", fmt.Errorf("%w: volume host path %q", ErrInvalidConfig, m.HostPath)
	}
	if m.Path.String() == "" {
		return "", fmt.Errorf("%w: empty mount path", ErrInvalidConfig)
	}
	return m.HostPath + " " + strings.TrimPrefix(m.Path.String(), "/") + " none bind,create=dir 0 0", nil
}

var bridgeRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,14}$`)

// RenderConfig builds the ordered LXC config items for c (SPEC §5.3). It is a
// pure function: the same input gives the same output. Every item is rendered
// explicitly so nothing depends on /etc/lxc/default.conf.
func RenderConfig(c ContainerConfig) ([]ConfigItem, error) {
	if c.Name.IsZero() {
		return nil, fmt.Errorf("%w: empty name", ErrInvalidConfig)
	}
	if !c.GPU && len(c.GPUs) > 0 {
		return nil, fmt.Errorf("%w: GPU indices given without GPU", ErrInvalidConfig)
	}
	if err := ValidateGPUs(c.GPUs); err != nil {
		return nil, err
	}
	limits, err := LimitItems(c.Limits)
	if err != nil {
		return nil, err
	}
	if !bridgeRe.MatchString(c.Bridge) {
		return nil, fmt.Errorf("%w: bridge %q", ErrInvalidConfig, c.Bridge)
	}
	if !filepath.IsAbs(c.LogFile) || filepath.Clean(c.LogFile) != c.LogFile {
		return nil, fmt.Errorf("%w: log file must be a clean absolute path", ErrInvalidConfig)
	}

	idmap := fmt.Sprintf("0 %d %d", idmapHostStart, idmapCount)

	items := []ConfigItem{
		{"lxc.uts.name", c.Name.String()},
		{"lxc.idmap", "u " + idmap},
		{"lxc.idmap", "g " + idmap},
		{"lxc.apparmor.profile", "generated"},
		{"lxc.apparmor.allow_nesting", NestingValue(c.Nesting)},
		{"lxc.net.0.type", "veth"},
		{"lxc.net.0.link", c.Bridge},
		{"lxc.net.0.flags", "up"},
		{"lxc.net.0.name", "eth0"},
		{"lxc.net.0.hwaddr", "00:16:3e:xx:xx:xx"}, // LXC fills in random digits once, at save
	}
	items = append(items, limits...)
	items = append(items,
		// The daemon starts autostart containers itself once their bridge
		// and storage are ready (SPEC §5.3), so LXC's own autostart
		// (Debian's lxc.service) must leave them alone.
		ConfigItem{"lxc.start.auto", "0"},
		ConfigItem{"lxc.log.file", c.LogFile},
		ConfigItem{"lxc.log.level", "INFO"},
	)
	for _, m := range c.Mounts {
		e, err := mountEntry(m)
		if err != nil {
			return nil, err
		}
		items = append(items, ConfigItem{"lxc.mount.entry", e})
	}
	if c.GPU {
		items = append(items,
			ConfigItem{"lxc.hook.mount", NVIDIAHook},
			ConfigItem{"lxc.environment", "NVIDIA_VISIBLE_DEVICES=" + visibleDevices(c.GPUs)},
			ConfigItem{"lxc.environment", "NVIDIA_DRIVER_CAPABILITIES=compute,utility"},
		)
	}
	for _, it := range items {
		if strings.ContainsAny(it.Value, "\n\r\x00#") || strings.ContainsAny(it.Key, "\n\r\x00# =") {
			return nil, fmt.Errorf("%w: forbidden character in %s", ErrInvalidConfig, it.Key)
		}
	}
	return items, nil
}

// mbToBytes renders MiB as a byte count. ValidateLimits bounds the input, so
// this cannot overflow; the check is defence in depth.
func mbToBytes(mb int) string {
	if mb < 0 || int64(mb) > math.MaxInt64>>20 {
		return "0"
	}
	return strconv.FormatInt(int64(mb)<<20, 10)
}

// ConfigIncludes returns the values of all lxc.include lines in the text of
// a saved LXC config file. liblxc expands includes while loading and does not
// return them through get_config_item, so they must be read from the file.
func ConfigIncludes(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == "lxc.include" {
			out = append(out, strings.TrimSpace(value))
		}
	}
	return out
}

// CheckIncludes verifies that every lxc.include value written by the download
// template points to a .conf file directly inside IncludeDir.
func CheckIncludes(values []string) error {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if filepath.Clean(v) != v || filepath.Dir(v) != IncludeDir || filepath.Ext(v) != ".conf" {
			return fmt.Errorf("%w: %q", ErrForbiddenInclude, v)
		}
	}
	return nil
}

var archRe = regexp.MustCompile(`^[a-z0-9_]{1,16}$`)

// ValidateDistroConfig checks replayed distro config lines: includes only
// from IncludeDir and a plain architecture name.
func ValidateDistroConfig(d DistroConfig) error {
	if len(d.Includes) == 0 {
		return fmt.Errorf("%w: distro config has no includes", ErrInvalidConfig)
	}
	if err := CheckIncludes(d.Includes); err != nil {
		return err
	}
	if !archRe.MatchString(d.Arch) {
		return fmt.Errorf("%w: architecture %q", ErrInvalidConfig, d.Arch)
	}
	return nil
}
