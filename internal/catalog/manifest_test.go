package catalog

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
)

var update = flag.Bool("update", false, "rewrite golden files")

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

const ollamaTOML = `
id = "ollama"
version = "1.0.0"
category = "ai"
[name]
en = "Ollama"
ar = "أولاما"
[description]
en = "Run large language models locally"
[runtime]
type = "oci"
base = "app-runner-debian13"
image = "docker.io/ollama/ollama@` + digest + `"
[resources]
cores = 4
memory_mb = 8192
disk_gb = 20
gpu = "required"
[[volumes]]
name = "models"
mount = "/root/.ollama"
size_gb = 100
backup = true
[[ports]]
name = "api"
internal = 11434
expose = "internal"
[[settings]]
key = "OLLAMA_KEEP_ALIVE"
label = { en = "Keep models loaded for" }
type = "select"
options = ["5m", "1h", "-1"]
default = "5m"
[health]
http = "http://127.0.0.1:11434/api/tags"
timeout_s = 60
`

const stackTOML = `
id = "notes"
version = "2.1.0"
category = "storage"
[name]
en = "Notes 100%"
[description]
en = "A two-service stack"
[runtime]
type = "oci"
base = "app-runner-debian13"
[resources]
cores = 2
memory_mb = 2048
disk_gb = 10
[[volumes]]
name = "db"
size_gb = 20
[[volumes]]
name = "files"
[[ports]]
name = "web"
internal = 8080
[[settings]]
key = "DB_PASSWORD"
label = { en = "Database password" }
type = "secret"
generate = true
[[settings]]
key = "ADMIN_USER"
label = { en = "Admin user" }
type = "string"
required = true
[[services]]
name = "db"
image = "docker.io/library/postgres@` + digest + `"
env = { POSTGRES_PASSWORD = "${DB_PASSWORD}", POSTGRES_USER = "notes" }
volumes = [ { volume = "db", mount = "/var/lib/postgresql/data" } ]
[[services]]
name = "web"
image = "ghcr.io/example/notes@` + digest + `"
command = ["serve", "--port=8080"]
env = { DB_PASS = "${DB_PASSWORD}", ADMIN = "${ADMIN_USER}", DB_HOST = "127.0.0.1", URL_HOST = "${ARILBOX_IPV4}" }
volumes = [ { volume = "files", mount = "/data" } ]
after = ["db"]
[health]
http = "http://127.0.0.1:8080/"
timeout_s = 120
`

func TestParseValid(t *testing.T) {
	m, err := Parse([]byte(ollamaTOML))
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "ollama" || m.Resources.GPU != GPURequired || m.Ports[0].Expose != "internal" {
		t.Errorf("manifest = %+v", m)
	}
	svcs := m.RunServices()
	if len(svcs) != 1 || svcs[0].Name != "ollama" || !svcs[0].GPU || !svcs[0].AllSettings || svcs[0].Mounts[0].Mount != "/root/.ollama" {
		t.Errorf("services = %+v", svcs)
	}
	s, err := Parse([]byte(stackTOML))
	if err != nil {
		t.Fatal(err)
	}
	if s.Resources.GPU != GPUNone || len(s.RunServices()) != 2 || len(s.Images()) != 2 {
		t.Errorf("stack = %+v", s)
	}
}

func TestParseRejects(t *testing.T) {
	tests := []struct {
		name, from, to string
		want           error
	}{
		{"unknown key", `category = "ai"`, "category = \"ai\"\nfoo = 1", ErrInvalidManifest},
		{"bad id", `id = "ollama"`, `id = "Ollama"`, ErrInvalidManifest},
		{"bad version", `version = "1.0.0"`, `version = "1.0"`, ErrInvalidManifest},
		{"latest", "ollama@" + digest, "ollama:latest", ErrInvalidManifest},
		{"tag only", "ollama@" + digest, "ollama:0.5.1", ErrInvalidManifest},
		{"tag and digest", "ollama@" + digest, "ollama:0.5.1@" + digest, ErrInvalidManifest},
		{"short name", "docker.io/ollama/ollama@", "ollama/ollama@", ErrInvalidManifest},
		{"short digest", digest, "sha256:abc", ErrInvalidManifest},
		{"other base", `base = "app-runner-debian13"`, `base = "debian"`, ErrInvalidManifest},
		{"script runtime", `type = "oci"`, `type = "script"`, ErrNotImplemented},
		{"lan port", `expose = "internal"`, `expose = "lan"`, ErrNotImplemented},
		{"bad gpu", `gpu = "required"`, `gpu = "yes"`, ErrInvalidManifest},
		{"no cores", `cores = 4`, `cores = 0`, ErrInvalidManifest},
		{"health host", "http://127.0.0.1:11434", "http://10.0.0.1:11434", ErrInvalidManifest},
		{"health other port", "http://127.0.0.1:11434", "http://127.0.0.1:9999", ErrInvalidManifest},
		{"health https", "http://127.0.0.1", "https://127.0.0.1", ErrInvalidManifest},
		{"health query", "/api/tags", "/api/tags?x=1", ErrInvalidManifest},
		{"health timeout", "timeout_s = 60", "timeout_s = 1", ErrInvalidManifest},
		{"mount proc", `mount = "/root/.ollama"`, `mount = "/proc/x"`, ErrInvalidManifest},
		{"bad setting key", `key = "OLLAMA_KEEP_ALIVE"`, `key = "keep alive"`, ErrInvalidManifest},
		{"reserved setting key", `key = "OLLAMA_KEEP_ALIVE"`, `key = "ARILBOX_IPV4"`, ErrInvalidManifest},
		{"default not an option", `default = "5m"`, `default = "2h"`, ErrInvalidManifest},
		{"bad option", `options = ["5m", "1h", "-1"]`, `options = ["5m", "a b"]`, ErrInvalidManifest},
		{"no name", `en = "Ollama"`, `fr = "Ollama"`, ErrInvalidManifest},
		{"name newline", `en = "Ollama"`, `en = "Oll\nama"`, ErrInvalidManifest},
		{"command with space", `gpu = "required"`, "gpu = \"required\"\n", nil}, // placeholder, replaced below
	}
	for _, tt := range tests[:len(tests)-1] {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(ollamaTOML, tt.from) {
				t.Fatalf("test bug: %q not in manifest", tt.from)
			}
			_, err := Parse([]byte(strings.Replace(ollamaTOML, tt.from, tt.to, 1)))
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
		})
	}

	stack := []struct{ name, from, to string }{
		{"secret default", "generate = true", `default = "x"`},
		{"generate on string", `type = "string"`, "type = \"string\"\ngenerate = true"},
		{"unknown volume", `volume = "files"`, `volume = "nope"`},
		{"after later service", `name = "db"
image`, `name = "db"
after = ["web"]
image`},
		{"unknown setting ref", `"${ADMIN_USER}"`, `"${NOPE}"`},
		{"partial ref", `"${ADMIN_USER}"`, `"user-${ADMIN_USER}"`},
		{"command space", `["serve", "--port=8080"]`, `["serve now"]`},
		{"command quote", `["serve", "--port=8080"]`, `["a\"b"]`},
		{"gpu service without gpu", `after = ["db"]`, "after = [\"db\"]\ngpu = true"},
		{"mount in stack volume", `name = "files"`, "name = \"files\"\nmount = \"/x\""},
		{"image and services", `base = "app-runner-debian13"`, "base = \"app-runner-debian13\"\nimage = \"docker.io/a/b@" + digest + "\""},
		{"service named twice", `name = "web"
image`, `name = "db"
image`},
	}
	for _, tt := range stack {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(stackTOML, tt.from) {
				t.Fatalf("test bug: %q not in manifest", tt.from)
			}
			if _, err := Parse([]byte(strings.Replace(stackTOML, tt.from, tt.to, 1))); !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestResolveSettings(t *testing.T) {
	m, _ := Parse([]byte(stackTOML))
	got, err := ResolveSettings(m, map[string]any{"ADMIN_USER": "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if got["ADMIN_USER"] != "alice" || len(got["DB_PASSWORD"]) != 32 {
		t.Errorf("settings = %v", got)
	}
	again, _ := ResolveSettings(m, map[string]any{"ADMIN_USER": "alice"})
	if again["DB_PASSWORD"] == got["DB_PASSWORD"] {
		t.Error("generated secrets repeat")
	}
	if got, _ := ResolveSettings(m, map[string]any{"ADMIN_USER": "a", "DB_PASSWORD": "mine"}); got["DB_PASSWORD"] != "mine" {
		t.Errorf("given secret replaced: %v", got)
	}
	for name, in := range map[string]map[string]any{
		"missing required": {},
		"empty required":   {"ADMIN_USER": ""},
		"unknown":          {"ADMIN_USER": "a", "EXTRA": "x"},
		"wrong type":       {"ADMIN_USER": 5.0},
		"newline":          {"ADMIN_USER": "a\nB=c"},
		"tab":              {"ADMIN_USER": "\talice"},
		"escape":           {"ADMIN_USER": "a\x1b[0m"},
	} {
		if _, err := ResolveSettings(m, in); !errors.Is(err, ErrInvalidSettings) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	// Errors never echo values.
	if _, err := ResolveSettings(m, map[string]any{"ADMIN_USER": "a\nsecret-value"}); err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Errorf("error leaks the value: %v", err)
	}

	o, _ := Parse([]byte(ollamaTOML))
	if got, _ := ResolveSettings(o, nil); got["OLLAMA_KEEP_ALIVE"] != "5m" {
		t.Errorf("default not applied: %v", got)
	}
	if _, err := ResolveSettings(o, map[string]any{"OLLAMA_KEEP_ALIVE": "2h"}); !errors.Is(err, ErrInvalidSettings) {
		t.Errorf("value outside options: %v", err)
	}
}

func TestRenderUnitsGolden(t *testing.T) {
	o, _ := Parse([]byte(ollamaTOML))
	s, _ := Parse([]byte(stackTOML))
	tests := []struct {
		golden   string
		m        *Manifest
		settings map[string]string
		gpu      bool
	}{
		{"ollama-gpu", o, map[string]string{"OLLAMA_KEEP_ALIVE": "1h"}, true},
		{"ollama-nogpu", o, map[string]string{"OLLAMA_KEEP_ALIVE": "5m"}, false},
		{"stack", s, map[string]string{"DB_PASSWORD": "pw-1", "ADMIN_USER": "alice", VarIPv4: "spoofed"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.golden, func(t *testing.T) {
			files, err := RenderUnits(tt.m, tt.settings, Target{Name: "box", IPv4: "10.88.0.7", GPU: tt.gpu})
			if err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			for _, f := range files {
				b.WriteString("=== " + f.Path)
				if f.Secret {
					b.WriteString(" (0600)")
				}
				b.WriteString("\n" + string(f.Content))
			}
			path := filepath.Join("testdata", tt.golden+".golden")
			if *update {
				if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("run with -update: %v", err)
			}
			if diff := cmp.Diff(string(want), b.String()); diff != "" {
				t.Errorf("(-golden +got):\n%s", diff)
			}
		})
	}
}

func TestLoadCatalog(t *testing.T) {
	fsys := fstest.MapFS{
		"apps/ollama/app.toml":  {Data: []byte(ollamaTOML)},
		"apps/ollama/icon.svg":  {Data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
		"apps/notes/app.toml":   {Data: []byte(stackTOML)},
		"apps/notes/icon.svg":   {Data: []byte("<html>not svg</html>")},
		"apps/renamed/app.toml": {Data: []byte(ollamaTOML)},
		"apps/broken/app.toml":  {Data: []byte("id = ")},
		"apps/README.md":        {Data: []byte("x")},
	}
	c, err := Load(fsys)
	if err == nil || !strings.Contains(err.Error(), "app notes") || !strings.Contains(err.Error(), "app renamed") || !strings.Contains(err.Error(), "app broken") {
		t.Errorf("errors = %v", err)
	}
	if got := c.List(); len(got) != 1 || got[0].Manifest.ID != "ollama" || got[0].Icon == nil {
		t.Errorf("apps = %+v", got)
	}
	if _, err := c.Get("notes"); !errors.Is(err, ErrAppNotFound) {
		t.Errorf("Get(notes) = %v", err)
	}
	if c, err := Load(fstest.MapFS{}); err != nil || len(c.List()) != 0 {
		t.Errorf("empty catalog = %v, %v", c, err)
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want int
	}{{"1.0.0", "1.0.0", 0}, {"1.0.0", "1.0.1", -1}, {"1.10.0", "1.9.9", 1}, {"2.0.0", "10.0.0", -1}} {
		if got := CompareVersions(tt.a, tt.b); got != tt.want {
			t.Errorf("CompareVersions(%s, %s) = %d", tt.a, tt.b, got)
		}
	}
}

// TestBuiltinCatalog loads the shipped catalog: all five v1 apps (SPEC
// §11.6) are valid and have icons.
func TestBuiltinCatalog(t *testing.T) {
	c, err := Load(os.DirFS(filepath.Join("..", "..", "catalog")))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, e := range c.List() {
		ids = append(ids, e.Manifest.ID)
		if e.Icon == nil {
			t.Errorf("%s has no icon", e.Manifest.ID)
		}
		settings := map[string]any{}
		for _, s := range e.Manifest.Settings {
			if s.Required && s.Default == nil && !s.Generate {
				settings[s.Key] = "x"
			}
		}
		values, err := ResolveSettings(e.Manifest, settings)
		if err != nil {
			t.Errorf("%s settings: %v", e.Manifest.ID, err)
			continue
		}
		if _, err := RenderUnits(e.Manifest, values, Target{Name: e.Manifest.ID, IPv4: "10.88.0.2", GPU: true}); err != nil {
			t.Errorf("%s render: %v", e.Manifest.ID, err)
		}
	}
	if diff := cmp.Diff([]string{"cloudflared", "comfyui", "nextcloud", "ollama", "open-webui"}, ids); diff != "" {
		t.Errorf("apps (-want +got):\n%s", diff)
	}
}
