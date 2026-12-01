//go:build lxc_integration

package tests

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
)

// TestAutostart: LXC's own autostart is off in the written config (so
// Debian's lxc.service never races the daemon at boot), and the daemon's
// autostart pass starts a stopped autostart container (SPEC §5.3).
func TestAutostart(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	name := newTestContainer(t, e, containers.CreateRequest{Autostart: true})

	cfg, err := os.ReadFile(filepath.Join("/var/lib/lxc", name.String(), "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg), "lxc.start.auto = 0\n") {
		t.Errorf("LXC config does not turn off LXC autostart:\n%s", cfg)
	}

	id, err := e.svc.Stop(ctx, name, 30*time.Second)
	e.mustSucceed(t, "stop", id, err, 2*time.Minute)
	res, err := e.svc.StartAutostart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Started, []string{name.String()}) {
		t.Fatalf("autostart started %v", res.Started)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		c, err := e.svc.Get(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if c.State == arilxc.StateRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("container is %s after autostart", c.State)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
