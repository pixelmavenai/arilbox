//go:build lxc_integration

// Package testutil holds helpers for integration tests that touch real LXC,
// ZFS and networking. Everything here only ever creates or removes objects
// whose names start with ItPrefix (and datasets under TestDataset), so a bug
// cannot harm the developer's own containers.
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	lxc "github.com/lxc/go-lxc"

	"github.com/pixelmavenai/arilbox/internal/execx"
)

const (
	// TestPrefix is required on every object an integration test creates.
	TestPrefix = "arilbox-test-"
	// ItPrefix is what these helpers generate and are allowed to clean up
	// automatically. Other arilbox-test-* objects (e.g. the developer's own
	// test containers) are never touched.
	ItPrefix = TestPrefix + "it-"
	// TestDataset is the only ZFS dataset root integration tests use.
	TestDataset = "tank/arilbox/test"
	// TestBridge, TestSubnet and TestNftTable are the isolated test network.
	TestBridge   = "arilbox-test-0"
	TestSubnet   = "10.89.0.1/24"
	TestNftTable = "arilbox_test"
)

// Run runs a program through execx (the only place programs are run).
// Intended for test assertions such as `zfs get` and `nft list`.
func Run(program execx.Program, args ...string) (string, error) {
	paths, err := execx.Resolve([]execx.Program{program}, nil)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := execx.NewReal(paths).Run(ctx, execx.Spec{Program: program, Args: args, Timeout: 2 * time.Minute})
	return string(out.Stdout), err
}

// RequireRoot skips the test when not running as root.
func RequireRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("integration test needs root")
	}
}

// RequireLXC skips the test if liblxc is not usable.
func RequireLXC(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(lxc.DefaultConfigPath()); err != nil {
		t.Skipf("LXC path %s not available: %v", lxc.DefaultConfigPath(), err)
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		t.Skip("cgroup v2 not available")
	}
}

// RequireZFS skips the test unless the pool of TestDataset is imported.
func RequireZFS(t *testing.T) {
	t.Helper()
	pool, _, _ := strings.Cut(TestDataset, "/")
	if _, err := Run(execx.Zfs, "list", "-H", "-o", "name", "--", pool); err != nil {
		t.Skipf("zfs pool %s not available: %v", pool, err)
	}
}

var nonName = regexp.MustCompile(`[^a-z0-9-]+`)

// TestName returns a unique, valid container name with ItPrefix derived from
// the test name, at most 63 characters.
func TestName(t *testing.T) string {
	t.Helper()
	var b [3]byte
	_, _ = rand.Read(b[:])
	slug := strings.Trim(nonName.ReplaceAllString(strings.ToLower(t.Name()), "-"), "-")
	suffix := "-" + hex.EncodeToString(b[:])
	if max := 63 - len(ItPrefix) - len(suffix); len(slug) > max {
		slug = strings.TrimRight(slug[:max], "-")
	}
	name := ItPrefix + slug + suffix
	MustBeTestName(name)
	return name
}

// MustBeTestName panics if name lacks ItPrefix. Every destructive helper calls
// it first. (Panicking is intended: this is a programmer error in a test.)
func MustBeTestName(name string) {
	if !strings.HasPrefix(name, ItPrefix) || len(name) <= len(ItPrefix) {
		panic(fmt.Sprintf("refusing to touch %q: not an integration-test name (%s*)", name, ItPrefix))
	}
}

// Ctx returns a context with timeout that is cancelled at test cleanup.
func Ctx(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

// CleanupCtx returns a fresh context for cleanup work, independent of the
// test's own (possibly expired) context.
func CleanupCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Minute)
}

// LeftoverContainers lists LXC containers with ItPrefix.
func LeftoverContainers() []string {
	var out []string
	for _, n := range lxc.DefinedContainerNames(lxc.DefaultConfigPath()) {
		if strings.HasPrefix(n, ItPrefix) {
			out = append(out, n)
		}
	}
	return out
}

// datasetRoots are the per-name dataset roots below TestDataset.
func datasetRoots() []string {
	return []string{TestDataset + "/containers", TestDataset + "/volumes", TestDataset + "/templates"}
}

// LeftoverDatasets lists rootfs, volume and template datasets under
// TestDataset whose name has ItPrefix (only the per-name level).
func LeftoverDatasets() []string {
	var res []string
	for _, root := range datasetRoots() {
		out, err := Run(execx.Zfs, "list", "-H", "-o", "name", "-d", "1", "-r", "--", root)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if strings.HasPrefix(l, root+"/"+ItPrefix) {
				res = append(res, l)
			}
		}
	}
	return res
}

// leftoverName returns the container name of a leftover dataset.
func leftoverName(ds string) string {
	for _, root := range datasetRoots() {
		if n, ok := strings.CutPrefix(ds, root+"/"); ok {
			return n
		}
	}
	return ""
}

// DestroyEverything removes a test container (or template builder)
// completely: kill, destroy its datasets (rootfs, volumes, a template of
// that name), recreate an empty rootfs dir and destroy the LXC definition.
// Missing pieces are fine. Errors are returned, not fatal. A template with
// clones can only go after the clones.
func DestroyEverything(name string) error {
	MustBeTestName(name)
	var errs []error
	ds := TestDataset + "/containers/" + name
	vols := TestDataset + "/volumes/" + name
	tpl := TestDataset + "/templates/" + name
	c, err := lxc.NewContainer(name, lxc.DefaultConfigPath())
	if err != nil {
		return err
	}
	defer func() { _ = c.Release() }()
	if c.Defined() && c.Running() {
		if err := c.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", name, err))
		}
	}
	for _, d := range []string{ds, vols, tpl} {
		if _, err := Run(execx.Zfs, "list", "-H", "--", d); err == nil {
			if _, err := Run(execx.Zfs, "destroy", "-r", "--", d); err != nil {
				errs = append(errs, fmt.Errorf("zfs destroy %s: %w", d, err))
			}
		}
	}
	if c.Defined() {
		_ = os.MkdirAll(c.ConfigPath()+"/"+name+"/rootfs", 0o755)
		if err := c.Destroy(); err != nil {
			errs = append(errs, fmt.Errorf("lxc destroy %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// CleanLeftovers removes ItPrefix containers and datasets left by crashed
// earlier runs, logging what it removed.
func CleanLeftovers(t *testing.T) {
	t.Helper()
	seen := map[string]bool{}
	for _, n := range LeftoverContainers() {
		seen[n] = true
	}
	for _, ds := range LeftoverDatasets() {
		seen[leftoverName(ds)] = true
	}
	// Two passes: a template can only be destroyed after its clones.
	for pass := 1; pass <= 2 && len(seen) > 0; pass++ {
		for n := range seen {
			t.Logf("removing leftover from an earlier run: %s", n)
			if err := DestroyEverything(n); err != nil {
				t.Logf("leftover cleanup of %s (pass %d): %v", n, pass, err)
				continue
			}
			delete(seen, n)
		}
	}
}

// AssertNoLeftovers fails the test if any ItPrefix container or dataset
// with the given name remains.
func AssertNoLeftovers(t *testing.T, name string) {
	t.Helper()
	MustBeTestName(name)
	for _, n := range LeftoverContainers() {
		if n == name {
			t.Errorf("leftover LXC container %s", n)
		}
	}
	for _, ds := range LeftoverDatasets() {
		if leftoverName(ds) == name {
			t.Errorf("leftover dataset %s", ds)
		}
	}
	if _, err := os.Stat(lxc.DefaultConfigPath() + "/" + name); err == nil {
		t.Errorf("leftover directory %s/%s", lxc.DefaultConfigPath(), name)
	}
}
