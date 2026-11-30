package arilxc

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/core"
)

var update = flag.Bool("update", false, "rewrite golden files")

func name(t *testing.T, s string) core.ContainerName {
	t.Helper()
	n, err := core.ParseContainerName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func baseConfig(t *testing.T) ContainerConfig {
	return ContainerConfig{
		Name:    name(t, "web"),
		Bridge:  "arilbox0",
		LogFile: "/var/log/arilbox/lxc/web.log",
	}
}

func renderText(items []ConfigItem) string {
	var b strings.Builder
	for _, it := range items {
		b.WriteString(it.Key + " = " + it.Value + "\n")
	}
	return b.String()
}

func TestRenderConfigGolden(t *testing.T) {
	tests := []struct {
		golden string
		mutate func(*ContainerConfig)
	}{
		{"default", func(*ContainerConfig) {}},
		{"limits", func(c *ContainerConfig) {
			c.Limits = Limits{Cores: 4, MemoryMB: 8192, SwapMB: 1024, PidsMax: 2048}
			c.Autostart = true
		}},
		{"one-core-min-memory", func(c *ContainerConfig) {
			c.Limits = Limits{Cores: 1, MemoryMB: 64}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.golden, func(t *testing.T) {
			c := baseConfig(t)
			tt.mutate(&c)
			items, err := RenderConfig(c)
			if err != nil {
				t.Fatal(err)
			}
			again, _ := RenderConfig(c)
			if diff := cmp.Diff(items, again); diff != "" {
				t.Fatalf("RenderConfig not deterministic:\n%s", diff)
			}
			path := filepath.Join("testdata", tt.golden+".golden")
			got := renderText(items)
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden (run with -update to create): %v", err)
			}
			if diff := cmp.Diff(string(want), got); diff != "" {
				t.Errorf("config mismatch (-golden +got):\n%s", diff)
			}
		})
	}
}

func TestRenderConfigRequiredAndForbiddenItems(t *testing.T) {
	items, err := RenderConfig(baseConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, it := range items {
		got[it.Key] = append(got[it.Key], it.Value)
	}
	required := map[string][]string{
		"lxc.idmap":                  {"u 0 100000 65536", "g 0 100000 65536"},
		"lxc.apparmor.profile":       {"generated"},
		"lxc.apparmor.allow_nesting": {"0"},
		"lxc.net.0.link":             {"arilbox0"},
		"lxc.cgroup2.pids.max":       {"4096"},
		"lxc.cgroup2.cpu.max":        {"max 100000"},
		"lxc.cgroup2.memory.max":     {"max"},
	}
	for k, want := range required {
		if diff := cmp.Diff(want, got[k]); diff != "" {
			t.Errorf("%s (-want +got):\n%s", k, diff)
		}
	}
	for k := range got {
		for _, bad := range []string{"lxc.include", "lxc.hook.", "lxc.cap.keep", "lxc.init.cmd", "lxc.execute.cmd", "lxc.environment", "lxc.cgroup2.devices.allow", "lxc.mount"} {
			if strings.HasPrefix(k, bad) {
				t.Errorf("forbidden item rendered: %s", k)
			}
		}
	}
}

func TestRenderConfigRejects(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*ContainerConfig)
		wantErr error
	}{
		{"zero name", func(c *ContainerConfig) { c.Name = core.ContainerName{} }, ErrInvalidConfig},
		{"nesting", func(c *ContainerConfig) { c.Nesting = true }, ErrNotImplemented},
		{"gpu", func(c *ContainerConfig) { c.GPU = true }, ErrNotImplemented},
		{"bridge injection", func(c *ContainerConfig) { c.Bridge = "br0\nlxc.include=/x" }, ErrInvalidConfig},
		{"bridge with space", func(c *ContainerConfig) { c.Bridge = "a b" }, ErrInvalidConfig},
		{"relative log", func(c *ContainerConfig) { c.LogFile = "log/web.log" }, ErrInvalidConfig},
		{"traversal log", func(c *ContainerConfig) { c.LogFile = "/var/log/../../etc/shadow" }, ErrInvalidConfig},
		{"log newline", func(c *ContainerConfig) { c.LogFile = "/var/log/a\nlxc.include = /x" }, ErrInvalidConfig},
		{"log hash", func(c *ContainerConfig) { c.LogFile = "/var/log/a#b" }, ErrInvalidConfig},
		{"negative cores", func(c *ContainerConfig) { c.Limits.Cores = -1 }, ErrInvalidLimits},
		{"too many cores", func(c *ContainerConfig) { c.Limits.Cores = 5000 }, ErrInvalidLimits},
		{"tiny memory", func(c *ContainerConfig) { c.Limits.MemoryMB = 10 }, ErrInvalidLimits},
		{"huge memory", func(c *ContainerConfig) { c.Limits.MemoryMB = 1 << 40 }, ErrInvalidLimits},
		{"negative swap", func(c *ContainerConfig) { c.Limits.SwapMB = -5 }, ErrInvalidLimits},
		{"tiny pids", func(c *ContainerConfig) { c.Limits.PidsMax = 3 }, ErrInvalidLimits},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := baseConfig(t)
			tt.mutate(&c)
			if _, err := RenderConfig(c); !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestHostileNamesRejectedBeforeRender(t *testing.T) {
	for _, s := range []string{"../etc", "/etc/shadow", "a\nlxc.include=/x", "a b", "web#1"} {
		if _, err := core.ParseContainerName(s); err == nil {
			t.Errorf("ParseContainerName(%q) accepted hostile name", s)
		}
	}
}

func TestParseTemplate(t *testing.T) {
	if tpl, err := ParseTemplate("debian", "13"); err != nil || tpl.String() != "debian/13" {
		t.Errorf("debian/13 = %v, %v", tpl, err)
	}
	for _, bad := range [][2]string{{"debian", "12"}, {"arch", "current"}, {"../x", "13"}, {"", ""}} {
		if _, err := ParseTemplate(bad[0], bad[1]); !errors.Is(err, ErrInvalidTemplate) {
			t.Errorf("ParseTemplate(%q, %q) error = %v", bad[0], bad[1], err)
		}
	}
	if n := len(AllowedTemplates()); n != 4 {
		t.Errorf("%d allowed templates, want 4", n)
	}
}

func TestCheckIncludes(t *testing.T) {
	ok := []string{"/usr/share/lxc/config/debian.common.conf", "/usr/share/lxc/config/debian.userns.conf "}
	if err := CheckIncludes(ok); err != nil {
		t.Errorf("valid includes rejected: %v", err)
	}
	for _, bad := range []string{
		"/etc/lxc/evil.conf",
		"/usr/share/lxc/config/../../../etc/x.conf",
		"/usr/share/lxc/config/sub/x.conf",
		"/usr/share/lxc/config/nesting",
		"relative.conf",
		"",
	} {
		if err := CheckIncludes([]string{bad}); !errors.Is(err, ErrForbiddenInclude) {
			t.Errorf("CheckIncludes(%q) error = %v, want ErrForbiddenInclude", bad, err)
		}
	}
}

func TestConfigIncludes(t *testing.T) {
	data := []byte(`# Template used to create this container: /usr/share/lxc/templates/lxc-download
# lxc.include = /etc/commented-out.conf
lxc.include = /usr/share/lxc/config/common.conf
lxc.include=/usr/share/lxc/config/userns.conf
  lxc.include =   /usr/share/lxc/config/debian.common.conf  
lxc.arch = linux64
lxc.rootfs.path = dir:/var/lib/lxc/x/rootfs
`)
	want := []string{
		"/usr/share/lxc/config/common.conf",
		"/usr/share/lxc/config/userns.conf",
		"/usr/share/lxc/config/debian.common.conf",
	}
	if diff := cmp.Diff(want, ConfigIncludes(data)); diff != "" {
		t.Errorf("ConfigIncludes mismatch (-want +got):\n%s", diff)
	}
	if got := ConfigIncludes(nil); got != nil {
		t.Errorf("ConfigIncludes(nil) = %q, want nil", got)
	}
}
