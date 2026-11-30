package core

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
)

// Default configuration values (SPEC §16).
const (
	DefaultBind       = "0.0.0.0:8443"
	DefaultTLSCert    = "/etc/arilbox/tls/cert.pem"
	DefaultTLSKey     = "/etc/arilbox/tls/key.pem"
	DefaultDataDir    = "/var/lib/arilbox"
	DefaultCatalogDir = "/usr/share/arilbox/catalog"
	DefaultLogDir     = "/var/log/arilbox"
	DefaultBridge     = "arilbox0"
	DefaultSubnet     = "10.88.0.1/24"
)

// StorageType is the kind of a storage pool.
type StorageType string

// Supported storage pool types.
const (
	StorageZFS StorageType = "zfs"
	StorageDir StorageType = "dir"
)

// Config is the daemon configuration loaded from config.toml.
type Config struct {
	Server   ServerConfig    `toml:"server"`
	Paths    PathsConfig     `toml:"paths"`
	Network  NetworkConfig   `toml:"network"`
	Storage  []StorageConfig `toml:"storage"`
	Defaults DefaultsConfig  `toml:"defaults"`
}

// ServerConfig configures the HTTPS listener.
type ServerConfig struct {
	Bind    string `toml:"bind"`
	TLSCert string `toml:"tls_cert"`
	TLSKey  string `toml:"tls_key"`
}

// PathsConfig holds filesystem locations used by the daemon.
type PathsConfig struct {
	DataDir    string `toml:"data_dir"`
	CatalogDir string `toml:"catalog_dir"`
	LogDir     string `toml:"log_dir"` // per-container LXC logs go to <log_dir>/lxc
}

// NetworkConfig configures the managed bridge.
type NetworkConfig struct {
	Bridge string `toml:"bridge"`
	Subnet string `toml:"subnet"`
}

// StorageConfig describes one storage pool. Dataset is set for zfs pools, Path
// for dir pools.
type StorageConfig struct {
	Name    string      `toml:"name"`
	Type    StorageType `toml:"type"`
	Dataset string      `toml:"dataset"`
	Path    string      `toml:"path"`
}

// DefaultsConfig holds defaults applied to new containers.
type DefaultsConfig struct {
	Storage  string         `toml:"storage"`
	Template TemplateConfig `toml:"template"`
}

// TemplateConfig selects a distribution image.
type TemplateConfig struct {
	Distro  string `toml:"distro"`
	Release string `toml:"release"`
}

var (
	poolNameRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	bridgeNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,14}$`) // IFNAMSIZ-1
	datasetRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*(/[A-Za-z0-9][A-Za-z0-9_.:-]*)*$`)
)

// LoadConfig reads and validates the TOML file at path. Relative paths inside the
// file are resolved against the file's directory.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	return ParseConfig(data, filepath.Dir(abs))
}

// ParseConfig parses and validates TOML config data. Relative filesystem paths
// are resolved against baseDir. Unknown keys are rejected.
func ParseConfig(data []byte, baseDir string) (*Config, error) {
	cfg := Config{
		Server:  ServerConfig{Bind: DefaultBind, TLSCert: DefaultTLSCert, TLSKey: DefaultTLSKey},
		Paths:   PathsConfig{DataDir: DefaultDataDir, CatalogDir: DefaultCatalogDir, LogDir: DefaultLogDir},
		Network: NetworkConfig{Bridge: DefaultBridge, Subnet: DefaultSubnet},
		Defaults: DefaultsConfig{
			Template: TemplateConfig{Distro: "debian", Release: "13"},
		},
	}
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, len(undecoded))
		for i, k := range undecoded {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("%w: unknown keys: %s", ErrInvalidConfig, strings.Join(keys, ", "))
	}
	cfg.resolvePaths(baseDir)
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) resolvePaths(baseDir string) {
	resolve := func(p *string) {
		if *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(baseDir, *p)
		}
		if *p != "" {
			*p = filepath.Clean(*p)
		}
	}
	resolve(&c.Server.TLSCert)
	resolve(&c.Server.TLSKey)
	resolve(&c.Paths.DataDir)
	resolve(&c.Paths.CatalogDir)
	resolve(&c.Paths.LogDir)
	for i := range c.Storage {
		if c.Storage[i].Type == StorageDir {
			resolve(&c.Storage[i].Path)
		}
	}
}

// Validate checks the configuration for consistency. All problems are reported
// together, each wrapped in ErrInvalidConfig.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("%w: "+format, append([]any{ErrInvalidConfig}, args...)...))
	}

	if !validBind(c.Server.Bind) {
		bad("server.bind %q: must be host:port with port 1-65535", c.Server.Bind)
	}
	if c.Server.TLSCert == "" || c.Server.TLSKey == "" {
		bad("server.tls_cert and server.tls_key are required")
	}
	if c.Paths.DataDir == "" {
		bad("paths.data_dir is required")
	}
	if c.Paths.LogDir == "" {
		bad("paths.log_dir is required")
	}
	if !bridgeNameRe.MatchString(c.Network.Bridge) {
		bad("network.bridge %q: invalid interface name", c.Network.Bridge)
	}
	if _, err := netip.ParsePrefix(c.Network.Subnet); err != nil {
		bad("network.subnet %q: %v", c.Network.Subnet, err)
	}

	seen := make(map[string]bool, len(c.Storage))
	for i, s := range c.Storage {
		where := fmt.Sprintf("storage[%d]", i)
		if !poolNameRe.MatchString(s.Name) || strings.HasSuffix(s.Name, "-") {
			bad("%s.name %q: invalid pool name", where, s.Name)
		} else if seen[s.Name] {
			bad("%s.name %q: duplicate pool name", where, s.Name)
		}
		seen[s.Name] = true
		switch s.Type {
		case StorageZFS:
			if !datasetRe.MatchString(s.Dataset) {
				bad("%s.dataset %q: invalid ZFS dataset", where, s.Dataset)
			}
			if s.Path != "" {
				bad("%s: path is not allowed for zfs pools", where)
			}
		case StorageDir:
			if s.Path == "" {
				bad("%s.path is required for dir pools", where)
			}
			if s.Dataset != "" {
				bad("%s: dataset is not allowed for dir pools", where)
			}
		default:
			bad("%s.type %q: must be zfs or dir", where, s.Type)
		}
	}

	if c.Defaults.Storage != "" && !seen[c.Defaults.Storage] {
		bad("defaults.storage %q: no such storage pool", c.Defaults.Storage)
	}
	return errors.Join(errs...)
}

// validBind reports whether s is host:port with a numeric port in 1-65535.
// An empty host (":8443") means all interfaces.
func validBind(s string) bool {
	_, port, err := net.SplitHostPort(s)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}
