package arilxc

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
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
		{"volumes", func(c *ContainerConfig) {
			a, _ := core.ParseMountPath("/srv/data")
			b, _ := core.ParseMountPath("/var/lib/postgresql")
			c.Mounts = []Mount{{HostPath: "/var/lib/arilbox/volumes/web/data", Path: a}, {HostPath: "/var/lib/arilbox/volumes/web/db", Path: b}}
		}},
		{"gpu-all", func(c *ContainerConfig) { c.GPU = true }},
		{"gpu-some-nesting", func(c *ContainerConfig) {
			c.GPU, c.GPUs, c.Nesting = true, []int{2, 0}, true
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
		{"gpu indices without gpu", func(c *ContainerConfig) { c.GPUs = []int{0} }, ErrInvalidConfig},
		{"gpu index too big", func(c *ContainerConfig) { c.GPU, c.GPUs = true, []int{64} }, ErrInvalidConfig},
		{"gpu index negative", func(c *ContainerConfig) { c.GPU, c.GPUs = true, []int{-1} }, ErrInvalidConfig},
		{"gpu index twice", func(c *ContainerConfig) { c.GPU, c.GPUs = true, []int{1, 1} }, ErrInvalidConfig},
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

func TestRenderConfigRejectsBadMounts(t *testing.T) {
	mp, _ := core.ParseMountPath("/srv/data")
	for _, m := range []Mount{
		{HostPath: "relative/path", Path: mp},
		{HostPath: "/a/../b", Path: mp},
		{HostPath: "/a b/c", Path: mp},
		{HostPath: "/a,b", Path: mp},
		{HostPath: "/a\nlxc.idmap = u 0 0 1", Path: mp},
		{HostPath: "/ok", Path: core.MountPath{}},
	} {
		c := baseConfig(t)
		c.Mounts = []Mount{m}
		if _, err := RenderConfig(c); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("mount %+v: error = %v, want ErrInvalidConfig", m, err)
		}
	}
}

func TestLimitItemsMatchRenderConfig(t *testing.T) {
	l := Limits{Cores: 2, MemoryMB: 1024, SwapMB: 0, PidsMax: 0}
	items, err := LimitItems(l)
	if err != nil {
		t.Fatal(err)
	}
	c := baseConfig(t)
	c.Limits = l
	all, _ := RenderConfig(c)
	for _, it := range items {
		if !slices.Contains(all, it) {
			t.Errorf("RenderConfig lacks %v", it)
		}
	}
	if _, err := LimitItems(Limits{MemoryMB: 1}); !errors.Is(err, ErrInvalidLimits) {
		t.Errorf("bad limits: %v", err)
	}
}

func TestValidateDistroConfig(t *testing.T) {
	if err := ValidateDistroConfig(MockDistroConfig()); err != nil {
		t.Errorf("mock distro config rejected: %v", err)
	}
	for name, d := range map[string]DistroConfig{
		"no includes":   {Arch: "linux64"},
		"bad include":   {Includes: []string{"/etc/lxc/x.conf"}, Arch: "linux64"},
		"arch newline":  {Includes: MockDistroConfig().Includes, Arch: "linux64\nlxc.include = /x"},
		"arch empty":    {Includes: MockDistroConfig().Includes},
		"arch too long": {Includes: MockDistroConfig().Includes, Arch: strings.Repeat("a", 17)},
	} {
		if err := ValidateDistroConfig(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
