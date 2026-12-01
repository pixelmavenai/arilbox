package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestParseConfigDefaults(t *testing.T) {
	cfg, err := ParseConfig(nil, "/base")
	if err != nil {
		t.Fatalf("ParseConfig(empty) error = %v", err)
	}
	want := &Config{
		Server:  ServerConfig{Bind: DefaultBind, TLSCert: DefaultTLSCert, TLSKey: DefaultTLSKey},
		Paths:   PathsConfig{DataDir: DefaultDataDir, CatalogDir: DefaultCatalogDir, LogDir: DefaultLogDir},
		Network: NetworkConfig{Bridge: DefaultBridge, Subnet: DefaultSubnet},
		Defaults: DefaultsConfig{
			Template: TemplateConfig{Distro: "debian", Release: "13"},
		},
	}
	if diff := cmp.Diff(want, cfg); diff != "" {
		t.Errorf("defaults mismatch (-want +got):\n%s", diff)
	}
}

func TestParseConfigFull(t *testing.T) {
	const data = `
[server]
bind = "127.0.0.1:9443"
tls_cert = "tls/cert.pem"
tls_key = "/abs/key.pem"

[paths]
data_dir = "./data"
catalog_dir = "/usr/share/arilbox/catalog"
log_dir = "log"

[network]
bridge = "arilbox0"
subnet = "10.88.0.1/24"

[[storage]]
name = "local-zfs"
type = "zfs"
dataset = "tank/arilbox"

[[storage]]
name = "local-dir"
type = "dir"
path = "storage"

[defaults]
storage = "local-zfs"
template = { distro = "ubuntu", release = "24.04" }
`
	cfg, err := ParseConfig([]byte(data), "/base")
	if err != nil {
		t.Fatalf("ParseConfig error = %v", err)
	}
	want := &Config{
		Server:  ServerConfig{Bind: "127.0.0.1:9443", TLSCert: "/base/tls/cert.pem", TLSKey: "/abs/key.pem"},
		Paths:   PathsConfig{DataDir: "/base/data", CatalogDir: "/usr/share/arilbox/catalog", LogDir: "/base/log"},
		Network: NetworkConfig{Bridge: "arilbox0", Subnet: "10.88.0.1/24"},
		Storage: []StorageConfig{
			{Name: "local-zfs", Type: StorageZFS, Dataset: "tank/arilbox"},
			{Name: "local-dir", Type: StorageDir, Path: "/base/storage"},
		},
		Defaults: DefaultsConfig{
			Storage:  "local-zfs",
			Template: TemplateConfig{Distro: "ubuntu", Release: "24.04"},
		},
	}
	if diff := cmp.Diff(want, cfg); diff != "" {
		t.Errorf("config mismatch (-want +got):\n%s", diff)
	}
}

func TestParseConfigInvalid(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantMsg string
	}{
		{"bad toml", `[server`, ""},
		{"unknown top-level key", `foo = 1`, "unknown keys: foo"},
		{"unknown nested key", "[server]\nlisten = \":1\"", "unknown keys: server.listen"},
		{"bind without port", "[server]\nbind = \"0.0.0.0\"", "server.bind"},
		{"bind port zero", "[server]\nbind = \":0\"", "server.bind"},
		{"bind port too large", "[server]\nbind = \":70000\"", "server.bind"},
		{"empty tls cert", "[server]\ntls_cert = \"\"", "tls_cert"},
		{"bad bridge", "[network]\nbridge = \"has space\"", "network.bridge"},
		{"bridge too long", "[network]\nbridge = \"abcdefghijklmnop\"", "network.bridge"},
		{"bad subnet", "[network]\nsubnet = \"10.88.0.1\"", "network.subnet"},
		{"bad storage type", "[[storage]]\nname = \"x\"\ntype = \"lvm\"", "must be zfs or dir"},
		{"zfs missing dataset", "[[storage]]\nname = \"x\"\ntype = \"zfs\"", "invalid ZFS dataset"},
		{"zfs bad dataset", "[[storage]]\nname = \"x\"\ntype = \"zfs\"\ndataset = \"-o/x\"", "invalid ZFS dataset"},
		{"zfs with path", "[[storage]]\nname = \"x\"\ntype = \"zfs\"\ndataset = \"tank/a\"\npath = \"/p\"", "path is not allowed"},
		{"dir missing path", "[[storage]]\nname = \"x\"\ntype = \"dir\"", "path is required"},
		{"bad pool name", "[[storage]]\nname = \"Local\"\ntype = \"dir\"\npath = \"/p\"", "invalid pool name"},
		{
			"duplicate pool",
			"[[storage]]\nname = \"x\"\ntype = \"dir\"\npath = \"/p\"\n[[storage]]\nname = \"x\"\ntype = \"dir\"\npath = \"/q\"",
			"duplicate pool name",
		},
		{"default storage missing", "[defaults]\nstorage = \"nope\"", "no such storage pool"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseConfig([]byte(tt.data), "/base")
			if !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("error = %v, want ErrInvalidConfig", err)
			}
			if tt.wantMsg != "" && !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("error = %q, want it to contain %q", err, tt.wantMsg)
			}
		})
	}
}

func TestLoadConfigResolvesRelativeToFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[paths]\ndata_dir = \"data\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig error = %v", err)
	}
	if want := filepath.Join(dir, "data"); cfg.Paths.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.Paths.DataDir, want)
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	_, err := LoadConfig(filepath.Join(t.TempDir(), "nope.toml"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error = %v, want os.ErrNotExist", err)
	}
}

// TestShippedConfigs: the configs in packaging/ load, and the storage example
// in the package's config is valid once uncommented.
func TestShippedConfigs(t *testing.T) {
	for _, f := range []string{"../../packaging/config.toml", "../../packaging/dev-config.toml"} {
		if _, err := LoadConfig(f); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	data, err := os.ReadFile("../../packaging/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(data, "/etc/arilbox")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Storage) != 0 || cfg.Server.Bind != DefaultBind || cfg.Paths.DataDir != DefaultDataDir {
		t.Errorf("shipped config = %+v", cfg)
	}
	var lines []string
	for _, l := range strings.Split(string(data), "\n") {
		switch t := strings.TrimPrefix(l, "# "); {
		case strings.HasPrefix(t, "[[storage]]"), strings.HasPrefix(t, "[defaults]"),
			strings.HasPrefix(t, "name ="), strings.HasPrefix(t, "type ="),
			strings.HasPrefix(t, "dataset ="), strings.HasPrefix(t, "storage ="):
			l = t
		}
		lines = append(lines, l)
	}
	cfg, err = ParseConfig([]byte(strings.Join(lines, "\n")), "/etc/arilbox")
	if err != nil {
		t.Fatalf("uncommented storage example: %v", err)
	}
	if len(cfg.Storage) != 1 || cfg.Storage[0].Dataset != "tank/arilbox" || cfg.Defaults.Storage != "local-zfs" {
		t.Errorf("uncommented config = %+v", cfg)
	}
}
