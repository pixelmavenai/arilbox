package containers

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/jobs"
)

func TestStartAutostart(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		auto bool
	}{{"stopped-auto", true}, {"running-auto", true}, {"manual", false}} {
		id, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, tc.name), Autostart: tc.auto})
		f.ok(t, id, err)
	}
	id, err := f.svc.Start(ctx, cn(t, "running-auto"))
	f.ok(t, id, err)
	// A container on a pool that is unavailable since this start.
	if err := f.mock.Create(ctx, arilxc.CreateSpec{Name: cn(t, "offline-auto")}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Insert(ctx, Record{Name: "offline-auto", Storage: "offline", Autostart: true}); err != nil {
		t.Fatal(err)
	}

	res, err := f.svc.StartAutostart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Started, []string{"stopped-auto"}) || len(res.Jobs) != 1 || res.Jobs[0] == "" {
		t.Errorf("started = %v, jobs = %v", res.Started, res.Jobs)
	}
	slices.Sort(res.Skipped)
	if !slices.Equal(res.Skipped, []string{"offline-auto", "running-auto"}) {
		t.Errorf("skipped = %v", res.Skipped)
	}
	list, err := f.runner.List(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range list {
		if j.Kind == KindStart && j.Target == "stopped-auto" {
			if j = f.wait(t, j.ID); j.Status != jobs.StatusSucceeded {
				t.Errorf("autostart job %s", j.Status)
			}
			return
		}
	}
	t.Error("no start job for stopped-auto")
}

func TestFirstStartSinceBoot(t *testing.T) {
	dir := t.TempDir()
	bootID := filepath.Join(dir, "boot_id")
	state := filepath.Join(dir, "last-boot-id")
	write := func(s string) {
		if err := os.WriteFile(bootID, []byte(s+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	steps := []struct {
		boot string
		want bool
	}{
		{"aaaa", true},  // never recorded
		{"aaaa", false}, // daemon restart, same boot
		{"bbbb", true},  // host rebooted
		{"bbbb", false},
	}
	for i, s := range steps {
		write(s.boot)
		got, err := FirstStartSinceBoot(bootID, state)
		if err != nil || got != s.want {
			t.Errorf("step %d: got %v, %v; want %v", i, got, err, s.want)
		}
	}
	if got, err := FirstStartSinceBoot(filepath.Join(dir, "missing"), state); !got || err == nil {
		t.Errorf("unreadable boot id: got %v, %v; want true and an error", got, err)
	}
}
