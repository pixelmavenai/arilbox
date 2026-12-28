package catalog

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"

	"github.com/pixelmavenai/arilbox/internal/core"
)

// Errors for manifests and settings.
var (
	// ErrInvalidManifest means an app manifest failed validation (SPEC §11.2).
	ErrInvalidManifest = errors.New("invalid app manifest")
	// ErrInvalidSettings means install settings failed validation.
	ErrInvalidSettings = errors.New("invalid app settings")
	// ErrNotImplemented means a manifest uses a feature planned for later.
	ErrNotImplemented = errors.New("not implemented yet")
)

// AppRunnerBase is the only runtime base in v1 (SPEC §11.1): the
// app-runner template family.
const AppRunnerBase = "app-runner-debian13"

// Built-in values a manifest's env may reference besides its settings;
// they are filled in at install time.
const (
	VarIPv4 = "ARILBOX_IPV4" // the app container's IPv4 address
	VarName = "ARILBOX_NAME" // the app container's name
)

func builtinVar(k string) bool { return k == VarIPv4 || k == VarName }

// GPU requirement of an app.
const (
	GPURequired = "required"
	GPUOptional = "optional"
	GPUNone     = "none"
)

// Setting types.
const (
	SettingString = "string"
	SettingNumber = "number"
	SettingBool   = "bool"
	SettingSelect = "select"
	SettingSecret = "secret"
)

// Manifest is an app manifest (catalog/apps/<id>/app.toml, SPEC §11.1).
type Manifest struct {
	ID          string            `toml:"id" json:"id"`
	Version     string            `toml:"version" json:"version"`
	Category    string            `toml:"category" json:"category"`
	Name        map[string]string `toml:"name" json:"name"`
	Description map[string]string `toml:"description" json:"description"`
	// ThirdParty marks an image not published by the app's own project.
	ThirdParty bool      `toml:"third_party" json:"third_party"`
	Runtime    Runtime   `toml:"runtime" json:"runtime"`
	Resources  Resources `toml:"resources" json:"resources"`
	Volumes    []Volume  `toml:"volumes" json:"volumes"`
	Ports      []Port    `toml:"ports" json:"ports"`
	Settings   []Setting `toml:"settings" json:"settings"`
	Health     Health    `toml:"health" json:"health"`
	// Services makes the app a stack of several containers (SPEC §11.1);
	// without it, Runtime.Image is the single service.
	Services []Service `toml:"services" json:"services"`
}

// Runtime says how the app runs.
type Runtime struct {
	Type    string            `toml:"type" json:"type"` // "oci" in v1
	Base    string            `toml:"base" json:"base"`
	Image   string            `toml:"image" json:"image,omitempty"`
	Command []string          `toml:"command" json:"command,omitempty"`
	Env     map[string]string `toml:"env" json:"env,omitempty"`
}

// Resources are the app container's limits.
type Resources struct {
	Cores    int    `toml:"cores" json:"cores"`
	MemoryMB int    `toml:"memory_mb" json:"memory_mb"`
	DiskGB   int    `toml:"disk_gb" json:"disk_gb"`
	GPU      string `toml:"gpu" json:"gpu"`
}

// Volume is a data volume of the app.
type Volume struct {
	Name   string `toml:"name" json:"name"`
	Mount  string `toml:"mount" json:"mount,omitempty"` // in the app's OCI container (single-service apps)
	SizeGB int    `toml:"size_gb" json:"size_gb"`
	Backup bool   `toml:"backup" json:"backup"`
}

// Port is a port the app listens on.
type Port struct {
	Name     string `toml:"name" json:"name"`
	Internal int    `toml:"internal" json:"internal"`
	Expose   string `toml:"expose" json:"expose"`
}

// Setting is a user setting, passed to the app as an environment variable.
type Setting struct {
	Key      string            `toml:"key" json:"key"`
	Label    map[string]string `toml:"label" json:"label"`
	Help     map[string]string `toml:"help" json:"help,omitempty"`
	Type     string            `toml:"type" json:"type"`
	Options  []string          `toml:"options" json:"options,omitempty"`
	Default  any               `toml:"default" json:"default,omitempty"`
	Required bool              `toml:"required" json:"required"`
	// Generate fills an empty secret with a random value.
	Generate bool `toml:"generate" json:"generate"`
}

// Health is how the app's health is checked (from inside its container).
type Health struct {
	HTTP     string `toml:"http" json:"http"`
	TimeoutS int    `toml:"timeout_s" json:"timeout_s"`
}

// Service is one OCI container of an app.
type Service struct {
	Name    string            `toml:"name" json:"name"`
	Image   string            `toml:"image" json:"image"`
	Command []string          `toml:"command" json:"command,omitempty"`
	Env     map[string]string `toml:"env" json:"env,omitempty"`
	Volumes []ServiceVolume   `toml:"volumes" json:"volumes,omitempty"`
	GPU     bool              `toml:"gpu" json:"gpu"`
	After   []string          `toml:"after" json:"after,omitempty"`
}

// ServiceVolume mounts an app volume into a service.
type ServiceVolume struct {
	Volume string `toml:"volume" json:"volume"`
	Mount  string `toml:"mount" json:"mount"`
}

var (
	versionRe  = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	categoryRe = regexp.MustCompile(`^[a-z]{1,20}$`)
	// A fully qualified image (registry host with a dot or port) pinned by
	// digest only: no tag, so no :latest (SPEC §11.2).
	imageRe     = regexp.MustCompile(`^[a-z0-9]+([.-][a-z0-9]+)*\.[a-z0-9]+(:[0-9]{1,5})?(/[a-z0-9]+([._-][a-z0-9]+)*)+@sha256:[a-f0-9]{64}$`)
	tokenRe     = regexp.MustCompile(`^[A-Za-z0-9._/:=@+,-]{1,256}$`)
	envKeyRe    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	envRefRe    = regexp.MustCompile(`^\$\{([A-Z][A-Z0-9_]{0,63})\}$`)
	portNameRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	healthPath  = regexp.MustCompile(`^/[A-Za-z0-9._~/-]*$`)
	optionRe    = regexp.MustCompile(`^[A-Za-z0-9._:/+-]{1,64}$`)
	settingType = []string{SettingString, SettingNumber, SettingBool, SettingSelect, SettingSecret}
)

// Limits on manifest values.
const (
	maxCommand    = 32
	maxEnv        = 64
	maxSettings   = 32
	maxServices   = 8
	maxText       = 500
	maxSettingLen = 1024
)

// Parse decodes and validates a manifest. Unknown keys are errors.
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	md, err := toml.Decode(string(data), &m)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		keys := make([]string, len(u))
		for i, k := range u {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%w: unknown keys %s", ErrInvalidManifest, strings.Join(keys, ", "))
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func bad(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalidManifest}, args...)...)
}

// plainText reports whether s is short printable text (no control
// characters, so it is safe in unit files and logs).
func plainText(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Validate checks every rule of SPEC §11.2 and the shapes used here.
func (m *Manifest) Validate() error {
	if _, err := core.ParseContainerName(m.ID); err != nil {
		return bad("id: %v", err)
	}
	if !versionRe.MatchString(m.Version) {
		return bad("version %q is not MAJOR.MINOR.PATCH", m.Version)
	}
	if !categoryRe.MatchString(m.Category) {
		return bad("category %q", m.Category)
	}
	if !plainText(m.Name["en"], 64) {
		return bad("name.en is required (plain text, up to 64 characters)")
	}
	if !plainText(m.Description["en"], maxText) {
		return bad("description.en is required (plain text, up to %d characters)", maxText)
	}
	if err := m.validateRuntime(); err != nil {
		return err
	}
	if err := m.validateResources(); err != nil {
		return err
	}
	settings, err := m.validateSettings()
	if err != nil {
		return err
	}
	vols, err := m.validateVolumes()
	if err != nil {
		return err
	}
	ports, err := m.validatePorts()
	if err != nil {
		return err
	}
	if err := m.validateServices(settings, vols); err != nil {
		return err
	}
	return m.validateHealth(ports)
}

func (m *Manifest) validateRuntime() error {
	switch m.Runtime.Type {
	case "oci":
	case "script", "image":
		return fmt.Errorf("%w: runtime type %q", ErrNotImplemented, m.Runtime.Type)
	default:
		return bad("runtime.type %q", m.Runtime.Type)
	}
	if m.Runtime.Base != AppRunnerBase {
		return bad("runtime.base must be %q", AppRunnerBase)
	}
	single := m.Runtime.Image != ""
	if single == (len(m.Services) > 0) {
		return bad("set either runtime.image or [[services]], not both or neither")
	}
	if !single && (len(m.Runtime.Command) > 0 || len(m.Runtime.Env) > 0) {
		return bad("runtime.command and runtime.env are for single-image apps; use [[services]] fields")
	}
	return nil
}

func validateImage(s string) error {
	if strings.Contains(s, ":latest") {
		return bad("image %q: :latest is not allowed; pin by digest", s)
	}
	if !imageRe.MatchString(s) {
		return bad("image %q must be registry/path@sha256:<digest> (no tag)", s)
	}
	return nil
}

func validateCommand(cmd []string) error {
	if len(cmd) > maxCommand {
		return bad("command has more than %d arguments", maxCommand)
	}
	for _, c := range cmd {
		if !tokenRe.MatchString(c) {
			return bad("command argument %q has characters outside [A-Za-z0-9._/:=@+,-]", c)
		}
	}
	return nil
}

func validateEnv(env map[string]string, settings map[string]Setting) error {
	if len(env) > maxEnv {
		return bad("more than %d environment variables", maxEnv)
	}
	for k, v := range env {
		if !envKeyRe.MatchString(k) {
			return bad("environment name %q", k)
		}
		if strings.Contains(v, "${") {
			sm := envRefRe.FindStringSubmatch(v)
			if sm == nil {
				return bad("env %s: a setting reference must be the whole value, like ${KEY}", k)
			}
			if _, ok := settings[sm[1]]; !ok && !builtinVar(sm[1]) {
				return bad("env %s refers to unknown setting %s", k, sm[1])
			}
			continue
		}
		if len(v) > maxSettingLen || strings.ContainsAny(v, "\n\r\x00") {
			return bad("env %s: value too long or with line breaks", k)
		}
	}
	return nil
}

func (m *Manifest) validateResources() error {
	r := m.Resources
	if r.Cores < 1 || r.Cores > 64 {
		return bad("resources.cores must be 1-64")
	}
	if r.MemoryMB < 128 || r.MemoryMB > 1<<20 {
		return bad("resources.memory_mb must be 128-%d", 1<<20)
	}
	if r.DiskGB < 1 || r.DiskGB > 1<<16 {
		return bad("resources.disk_gb must be 1-%d", 1<<16)
	}
	switch r.GPU {
	case GPURequired, GPUOptional, GPUNone:
	case "":
		m.Resources.GPU = GPUNone
	default:
		return bad("resources.gpu %q (required, optional or none)", r.GPU)
	}
	return nil
}

func (m *Manifest) validateVolumes() (map[string]Volume, error) {
	vols := map[string]Volume{}
	if len(m.Volumes) > 8 {
		return nil, bad("at most 8 volumes")
	}
	for _, v := range m.Volumes {
		if _, err := core.ParseVolumeName(v.Name); err != nil {
			return nil, bad("volume %q: %v", v.Name, err)
		}
		if _, dup := vols[v.Name]; dup {
			return nil, bad("volume %s listed twice", v.Name)
		}
		if v.SizeGB < 0 || v.SizeGB > 1<<16 {
			return nil, bad("volume %s: size_gb must be 0-%d", v.Name, 1<<16)
		}
		if m.Runtime.Image != "" {
			if _, err := core.ParseMountPath(v.Mount); err != nil {
				return nil, bad("volume %s: mount: %v", v.Name, err)
			}
		} else if v.Mount != "" {
			return nil, bad("volume %s: in a stack, services give the mount path", v.Name)
		}
		vols[v.Name] = v
	}
	return vols, nil
}

func (m *Manifest) validatePorts() (map[int]bool, error) {
	ports := map[int]bool{}
	names := map[string]bool{}
	for i := range m.Ports {
		p := &m.Ports[i]
		if !portNameRe.MatchString(p.Name) || names[p.Name] {
			return nil, bad("port name %q is invalid or used twice", p.Name)
		}
		names[p.Name] = true
		if p.Internal < 1 || p.Internal > 65535 || ports[p.Internal] {
			return nil, bad("port %s: internal must be 1-65535 and unique", p.Name)
		}
		ports[p.Internal] = true
		switch p.Expose {
		case "":
			p.Expose = "internal"
		case "internal":
		case "lan", "tunnel":
			return nil, fmt.Errorf("%w: port %s: expose = %q", ErrNotImplemented, p.Name, p.Expose)
		default:
			return nil, bad("port %s: expose %q", p.Name, p.Expose)
		}
	}
	return ports, nil
}

func (m *Manifest) validateSettings() (map[string]Setting, error) {
	if len(m.Settings) > maxSettings {
		return nil, bad("at most %d settings", maxSettings)
	}
	out := map[string]Setting{}
	for _, s := range m.Settings {
		if !envKeyRe.MatchString(s.Key) || strings.HasPrefix(s.Key, "ARILBOX_") {
			return nil, bad("setting key %q must look like an environment variable (not ARILBOX_*)", s.Key)
		}
		if _, dup := out[s.Key]; dup {
			return nil, bad("setting %s listed twice", s.Key)
		}
		if !plainText(s.Label["en"], 64) {
			return nil, bad("setting %s: label.en is required", s.Key)
		}
		if h, ok := s.Help["en"]; ok && !plainText(h, maxText) {
			return nil, bad("setting %s: help.en", s.Key)
		}
		if !slices.Contains(settingType, s.Type) {
			return nil, bad("setting %s: type %q", s.Key, s.Type)
		}
		if (s.Type == SettingSelect) != (len(s.Options) > 0) {
			return nil, bad("setting %s: options are required for select and only for select", s.Key)
		}
		for _, o := range s.Options {
			if !optionRe.MatchString(o) {
				return nil, bad("setting %s: option %q", s.Key, o)
			}
		}
		if s.Generate && s.Type != SettingSecret {
			return nil, bad("setting %s: generate is only for secrets", s.Key)
		}
		if s.Default != nil {
			if s.Type == SettingSecret {
				return nil, bad("setting %s: secrets cannot have a default", s.Key)
			}
			if _, err := settingValue(s, s.Default); err != nil {
				return nil, bad("setting %s: default: %v", s.Key, err)
			}
		}
		out[s.Key] = s
	}
	return out, nil
}

func (m *Manifest) validateServices(settings map[string]Setting, vols map[string]Volume) error {
	if m.Runtime.Image != "" {
		if err := validateImage(m.Runtime.Image); err != nil {
			return err
		}
		if err := validateCommand(m.Runtime.Command); err != nil {
			return err
		}
		return validateEnv(m.Runtime.Env, settings)
	}
	if len(m.Services) > maxServices {
		return bad("at most %d services", maxServices)
	}
	seen := map[string]bool{}
	for _, s := range m.Services {
		if !portNameRe.MatchString(s.Name) || seen[s.Name] {
			return bad("service name %q is invalid or used twice", s.Name)
		}
		if err := validateImage(s.Image); err != nil {
			return err
		}
		if err := validateCommand(s.Command); err != nil {
			return err
		}
		if err := validateEnv(s.Env, settings); err != nil {
			return err
		}
		mounts := map[string]bool{}
		for _, sv := range s.Volumes {
			if _, ok := vols[sv.Volume]; !ok {
				return bad("service %s: unknown volume %q", s.Name, sv.Volume)
			}
			if _, err := core.ParseMountPath(sv.Mount); err != nil || mounts[sv.Mount] {
				return bad("service %s: mount %q is invalid or used twice", s.Name, sv.Mount)
			}
			mounts[sv.Mount] = true
		}
		if s.GPU && m.Resources.GPU == GPUNone {
			return bad("service %s wants the GPU but resources.gpu is none", s.Name)
		}
		for _, a := range s.After {
			if !seen[a] {
				return bad("service %s: after %q must name an earlier service", s.Name, a)
			}
		}
		seen[s.Name] = true
	}
	return nil
}

func (m *Manifest) validateHealth(ports map[int]bool) error {
	h := m.Health
	if h.HTTP == "" {
		return bad("health.http is required")
	}
	u, err := url.Parse(h.HTTP)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return bad("health.http must be http://127.0.0.1:<port>/<path>")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || !ports[port] {
		return bad("health.http must use one of the app's ports")
	}
	if u.Path != "" && !healthPath.MatchString(u.Path) {
		return bad("health.http path %q", u.Path)
	}
	if h.TimeoutS < 5 || h.TimeoutS > 1800 {
		return bad("health.timeout_s must be 5-1800")
	}
	return nil
}

// RunService is a normalized service: what the unit renderer needs.
type RunService struct {
	Name    string
	Image   string
	Command []string
	Env     map[string]string // literals and ${KEY} references
	Mounts  []ServiceVolume
	GPU     bool
	After   []string
	// AllSettings exports every setting as an environment variable
	// (single-image apps).
	AllSettings bool
}

// RunServices returns the app's services; a single-image app is one
// service named after the app, with every volume and setting.
func (m *Manifest) RunServices() []RunService {
	if m.Runtime.Image != "" {
		var mounts []ServiceVolume
		for _, v := range m.Volumes {
			mounts = append(mounts, ServiceVolume{Volume: v.Name, Mount: v.Mount})
		}
		return []RunService{{
			Name: m.ID, Image: m.Runtime.Image, Command: m.Runtime.Command, Env: m.Runtime.Env,
			Mounts: mounts, GPU: m.Resources.GPU != GPUNone, AllSettings: true,
		}}
	}
	out := make([]RunService, len(m.Services))
	for i, s := range m.Services {
		out[i] = RunService{Name: s.Name, Image: s.Image, Command: s.Command, Env: s.Env, Mounts: s.Volumes, GPU: s.GPU, After: s.After}
	}
	return out
}

// Images returns the app's images in service order.
func (m *Manifest) Images() []string {
	var out []string
	for _, s := range m.RunServices() {
		out = append(out, s.Image)
	}
	return out
}

// settingValue converts a decoded value (TOML or JSON) to its string form
// for the environment, checking it against the setting.
func settingValue(s Setting, v any) (string, error) {
	switch s.Type {
	case SettingBool:
		b, ok := v.(bool)
		if !ok {
			return "", errors.New("must be true or false")
		}
		return strconv.FormatBool(b), nil
	case SettingNumber:
		var n int64
		switch x := v.(type) {
		case int64:
			n = x
		case int:
			n = int64(x)
		case float64:
			if x != float64(int64(x)) {
				return "", errors.New("must be a whole number")
			}
			n = int64(x)
		default:
			return "", errors.New("must be a number")
		}
		return strconv.FormatInt(n, 10), nil
	}
	str, ok := v.(string)
	if !ok {
		return "", errors.New("must be text")
	}
	if len(str) > maxSettingLen || strings.ContainsFunc(str, unicode.IsControl) {
		return "", fmt.Errorf("must be one line of at most %d bytes, without tabs or control characters", maxSettingLen)
	}
	if s.Type == SettingSelect && !slices.Contains(s.Options, str) {
		return "", fmt.Errorf("must be one of %s", strings.Join(s.Options, ", "))
	}
	return str, nil
}

// CompareVersions compares MAJOR.MINOR.PATCH versions (both validated).
func CompareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range 3 {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}
