package containers

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

func sn(t *testing.T, s string) core.SnapshotName {
	t.Helper()
	n, err := core.ParseSnapshotName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *fixture) ok(t *testing.T, id string, err error) jobs.Job {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	j := f.wait(t, id)
	if j.Status != jobs.StatusSucceeded {
		t.Fatalf("job %s = %s (%s at %s): %s", j.Kind, j.Status, j.ErrorCode, j.ErrorStep, j.Error)
	}
	return j
}

func (f *fixture) running(t *testing.T, name string) {
	t.Helper()
	f.create(t, name)
	id, err := f.svc.Start(context.Background(), cn(t, name))
	f.ok(t, id, err)
}

func TestCreateWithVolumesAndQuota(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id, err := f.svc.Create(ctx, CreateRequest{
		Name: cn(t, "web"), Limits: arilxc.Limits{DiskGB: 20},
		Volumes: []VolumeRequest{{Name: vn(t, "data"), SizeGB: 5, Path: mp(t, "/srv/data")}, {Name: vn(t, "logs"), Path: mp(t, "/var/log/app")}},
	})
	f.ok(t, id, err)
	if f.storage.Quota("web") != 20 {
		t.Errorf("quota = %d", f.storage.Quota("web"))
	}
	if got := f.storage.VolumeNames("web"); !slices.Equal(got, []string{"data", "logs"}) {
		t.Errorf("volumes = %v", got)
	}
	mounts := f.mock.Mounts(cn(t, "web"))
	if len(mounts) != 2 || mounts[0].HostPath != "/var/lib/arilbox/volumes/web/data" || mounts[1].Path.String() != "/var/log/app" {
		t.Errorf("mounts = %+v", mounts)
	}
	c, err := f.svc.Get(ctx, cn(t, "web"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Volumes) != 2 || c.Volumes[0].Path != "/srv/data" || c.Volumes[0].SizeGB != 5 || c.Volumes[0].UsedBytes == 0 {
		t.Errorf("container volumes = %+v", c.Volumes)
	}
}

func TestCreateFailureKeepsAdoptedVolumes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	// A volume kept from an earlier container named web.
	if _, err := f.storage.CreateVolume(ctx, "local-zfs", cn(t, "web"), storage.VolumeSpec{Name: vn(t, "old")}, -1, -1); err != nil {
		t.Fatal(err)
	}
	f.mock.FailOn(arilxc.OpCreate, arilxc.ErrTemplateDownload)
	id, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, "web"), Volumes: []VolumeRequest{
		{Name: vn(t, "old"), Path: mp(t, "/srv/old")}, {Name: vn(t, "new"), Path: mp(t, "/srv/new")}}})
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(t, id); j.Status != jobs.StatusFailed || j.ErrorStep != "create_rootfs" {
		t.Fatalf("job = %s at %s", j.Status, j.ErrorStep)
	}
	if got := f.storage.VolumeNames("web"); !slices.Equal(got, []string{"old"}) {
		t.Errorf("after failed create volumes = %v, want only the adopted one", got)
	}
	if !slices.Contains(f.storage.Ops(), "adopt-volume:web/old") {
		t.Errorf("ops = %v", f.storage.Ops())
	}
}

func TestDeleteKeepVolumes(t *testing.T) {
	for _, keep := range []bool{true, false} {
		f := newFixture(t)
		ctx := context.Background()
		id, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, "web"), Volumes: []VolumeRequest{{Name: vn(t, "data"), Path: mp(t, "/srv")}}})
		f.ok(t, id, err)
		id, err = f.svc.Delete(ctx, cn(t, "web"), false, keep)
		f.ok(t, id, err)
		if got := len(f.storage.VolumeNames("web")) == 1; got != keep {
			t.Errorf("keep=%v: volume still there = %v", keep, got)
		}
		if keep {
			// A new container with the same name adopts the kept volume.
			id, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, "web"), Volumes: []VolumeRequest{{Name: vn(t, "data"), Path: mp(t, "/srv")}}})
			j := f.ok(t, id, err)
			if !slices.ContainsFunc(j.Steps[1].Log, func(l string) bool { return strings.Contains(l, "reusing the kept volume") }) {
				t.Errorf("create log = %v", j.Steps[1].Log)
			}
		}
	}
}

func TestSnapshotModifyRestore(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.running(t, "web")
	name := cn(t, "web")

	f.storage.SetContent("web", "before")
	id, err := f.svc.CreateSnapshot(ctx, name, sn(t, "s1"), true)
	f.ok(t, id, err)
	if _, err := f.svc.CreateSnapshot(ctx, name, sn(t, "s1"), false); !errors.Is(err, storage.ErrSnapshotExists) {
		t.Errorf("duplicate snapshot: %v", err)
	}
	f.storage.SetContent("web", "after")

	j := f.done(t)(f.svc.RestoreSnapshot(ctx, name, sn(t, "s1"), false))
	var steps []string
	for _, s := range j.Steps {
		steps = append(steps, s.ID)
	}
	if !slices.Equal(steps, []string{"stop", "rollback", "start"}) {
		t.Errorf("restore steps of a running container = %v", steps)
	}
	if got := f.storage.Content("web"); got != "before" {
		t.Errorf("content after restore = %q, want before", got)
	}
	if info, _ := f.mock.Info(ctx, name); info.State != arilxc.StateRunning {
		t.Errorf("state after restore = %s, want running again", info.State)
	}
	snaps, err := f.svc.Snapshots(ctx, name)
	if err != nil || len(snaps) != 1 || snaps[0].Name != "s1" {
		t.Errorf("Snapshots = %+v, %v", snaps, err)
	}
}

// done waits for a submitted job and requires success.
func (f *fixture) done(t *testing.T) func(string, error) jobs.Job {
	return func(id string, err error) jobs.Job {
		t.Helper()
		return f.ok(t, id, err)
	}
}

func TestRestoreOlderSnapshotNeedsDiscard(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.create(t, "web")
	name := cn(t, "web")
	for _, s := range []string{"one", "two", "three"} {
		f.storage.SetContent("web", s)
		id, err := f.svc.CreateSnapshot(ctx, name, sn(t, s), false)
		f.ok(t, id, err)
	}
	_, err := f.svc.RestoreSnapshot(ctx, name, sn(t, "one"), false)
	var nl *storage.NotLatestError
	if !errors.As(err, &nl) || !slices.Equal(nl.Newer, []string{"two", "three"}) {
		t.Fatalf("restore older without discard = %v", err)
	}
	j := f.done(t)(f.svc.RestoreSnapshot(ctx, name, sn(t, "one"), true))
	if len(j.Steps) != 1 || j.Steps[0].ID != "rollback" {
		t.Errorf("restore of a stopped container: steps = %+v", j.Steps)
	}
	if snaps, _ := f.svc.Snapshots(ctx, name); len(snaps) != 1 || f.storage.Content("web") != "one" {
		t.Errorf("after discard: snapshots=%v content=%q", snaps, f.storage.Content("web"))
	}
	if _, err := f.svc.RestoreSnapshot(ctx, name, sn(t, "nope"), true); !errors.Is(err, storage.ErrSnapshotNotFound) {
		t.Errorf("unknown snapshot: %v", err)
	}
}

func TestRestoreFailureStartsContainerAgain(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.running(t, "web")
	name := cn(t, "web")
	f.done(t)(f.svc.CreateSnapshot(ctx, name, sn(t, "s1"), false))
	f.storage.FailRollback = errors.New("zfs busy")
	id, err := f.svc.RestoreSnapshot(ctx, name, sn(t, "s1"), false)
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(t, id); j.Status != jobs.StatusFailed || j.ErrorStep != "rollback" {
		t.Fatalf("job = %s at %s", j.Status, j.ErrorStep)
	}
	if info, _ := f.mock.Info(ctx, name); info.State != arilxc.StateRunning {
		t.Errorf("state after failed restore = %s, want running", info.State)
	}
}

func TestDeleteSnapshot(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.create(t, "web")
	name := cn(t, "web")
	if _, err := f.svc.DeleteSnapshot(ctx, name, sn(t, "nope")); !errors.Is(err, storage.ErrSnapshotNotFound) {
		t.Errorf("unknown: %v", err)
	}
	f.done(t)(f.svc.CreateSnapshot(ctx, name, sn(t, "s1"), false))
	f.done(t)(f.svc.DeleteSnapshot(ctx, name, sn(t, "s1")))
	if snaps, _ := f.svc.Snapshots(ctx, name); len(snaps) != 0 {
		t.Errorf("snapshots = %v", snaps)
	}
	if _, err := f.svc.Snapshots(ctx, cn(t, "ghost")); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("unmanaged: %v", err)
	}
}

func TestUpdate(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.running(t, "web")
	name := cn(t, "web")
	limits := arilxc.Limits{Cores: 2, MemoryMB: 2048, DiskGB: 30}
	auto, desc := true, "web server"
	f.done(t)(f.svc.Update(ctx, name, UpdateRequest{Limits: &limits, Autostart: &auto, Description: &desc}))
	if l, _ := f.mock.Limits(name); l != limits || !f.mock.Autostart(name) || f.storage.Quota("web") != 30 {
		t.Errorf("applied: limits=%+v autostart=%v quota=%d", l, f.mock.Autostart(name), f.storage.Quota("web"))
	}
	c, _ := f.svc.Get(ctx, name)
	if c.Limits != limits || !c.Autostart || c.Description != desc {
		t.Errorf("record = %+v", c)
	}

	// A quota below usage fails and nothing else changes.
	f.storage.UsedGB["web"] = 50
	smaller := arilxc.Limits{Cores: 4, MemoryMB: 4096, DiskGB: 10}
	id, err := f.svc.Update(ctx, name, UpdateRequest{Limits: &smaller})
	if err != nil {
		t.Fatal(err)
	}
	if j := f.wait(t, id); j.Status != jobs.StatusFailed || j.ErrorStep != "quota" {
		t.Fatalf("job = %s at %s", j.Status, j.ErrorStep)
	}
	if l, _ := f.mock.Limits(name); l != limits {
		t.Errorf("limits changed by a failed update: %+v", l)
	}
	if c, _ := f.svc.Get(ctx, name); c.Limits != limits {
		t.Errorf("record changed by a failed update: %+v", c.Limits)
	}

	for _, req := range []UpdateRequest{{}, {Limits: &arilxc.Limits{MemoryMB: 1}}, {Description: ptr(strings.Repeat("x", 1025))}} {
		if _, err := f.svc.Update(ctx, name, req); err == nil {
			t.Errorf("Update(%+v) accepted", req)
		}
	}
}

func ptr[T any](v T) *T { return &v }
