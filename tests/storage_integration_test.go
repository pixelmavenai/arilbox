//go:build lxc_integration

package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/testutil"
)

// TestSnapshotRestoreVolumesQuota is the M4 acceptance test: snapshot →
// modify → restore returns the container (rootfs and volume) to its prior
// state. It also checks volume ownership, the disk quota, live limits, and
// that kept volumes survive delete and are adopted with their data.
func TestSnapshotRestoreVolumesQuota(t *testing.T) {
	e := setup(t)
	raw := testutil.TestName(t)
	name, err := core.ParseContainerName(raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := testutil.DestroyEverything(raw); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	ctx := context.Background()
	vol, _ := core.ParseVolumeName("data")
	mount, _ := core.ParseMountPath("/srv/data")
	createReq := containers.CreateRequest{
		Name:    name,
		Limits:  arilxc.Limits{Cores: 1, MemoryMB: 512, DiskGB: 1},
		Volumes: []containers.VolumeRequest{{Name: vol, SizeGB: 1, Path: mount}},
	}

	id, err := e.svc.Create(ctx, createReq)
	e.mustSucceed(t, "create", id, err, 15*time.Minute)
	id, err = e.svc.Start(ctx, name)
	e.mustSucceed(t, "start", id, err, 3*time.Minute)

	// The volume is mounted, owned by the container's root and writable.
	if got := strings.TrimSpace(execOK(t, e.backend, name, "stat", "-c", "%u:%g", "/srv/data")); got != "0:0" {
		t.Errorf("volume owner inside = %q, want 0:0", got)
	}
	hostPath := e.storage.VolumePath(name, vol)
	if st, err := os.Stat(hostPath); err != nil {
		t.Errorf("volume on host: %v", err)
	} else if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Uid != arilxc.ContainerRootHostID {
		t.Errorf("volume owner on host = %+v, want uid %d", st.Sys(), arilxc.ContainerRootHostID)
	}

	write := func(rootfs, volume string) {
		t.Helper()
		execOK(t, e.backend, name, "sh", "-c", "printf %s "+rootfs+" > /root/state && printf %s "+volume+" > /srv/data/state && sync")
	}
	read := func() string {
		t.Helper()
		return strings.TrimSpace(execOK(t, e.backend, name, "sh", "-c", "cat /root/state; echo; cat /srv/data/state"))
	}

	// Snapshot -> modify -> restore.
	write("before", "vol-before")
	snap, _ := core.ParseSnapshotName("s1")
	id, err = e.svc.CreateSnapshot(ctx, name, snap, true)
	e.mustSucceed(t, "snapshot", id, err, 2*time.Minute)
	write("after", "vol-after")
	if got := read(); got != "after\nvol-after" {
		t.Fatalf("after modify = %q", got)
	}
	id, err = e.svc.RestoreSnapshot(ctx, name, snap, false)
	e.mustSucceed(t, "restore", id, err, 3*time.Minute)
	if info, _ := e.svc.Get(ctx, name); info.State != arilxc.StateRunning {
		t.Errorf("state after restore = %s, want running", info.State)
	}
	if got := read(); got != "before\nvol-before" {
		t.Fatalf("after restore = %q, want the snapshot's content", got)
	}
	snaps, err := e.svc.Snapshots(ctx, name)
	if err != nil || len(snaps) != 1 || len(snaps[0].Volumes) != 1 {
		t.Errorf("snapshots = %+v, %v", snaps, err)
	}

	// Disk quota: 1 GiB on the rootfs. Random data does not compress.
	out, err := e.backend.Exec(ctx, name, []string{"dd", "if=/dev/urandom", "of=/root/big", "bs=1M", "count=1300"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.ExitCode == 0 || !strings.Contains(strings.ToLower(string(out.Stderr)), "quota") {
		t.Errorf("writing past the quota: exit %d, stderr %q", out.ExitCode, out.Stderr)
	}
	execOK(t, e.backend, name, "rm", "-f", "/root/big")

	// Live limits.
	more := arilxc.Limits{Cores: 1, MemoryMB: 256, DiskGB: 2}
	id, err = e.svc.Update(ctx, name, containers.UpdateRequest{Limits: &more})
	e.mustSucceed(t, "update", id, err, time.Minute)
	if got := strings.TrimSpace(execOK(t, e.backend, name, "cat", "/sys/fs/cgroup/memory.max")); got != "268435456" {
		t.Errorf("memory.max after update = %q", got)
	}
	cfg, err := os.ReadFile(filepath.Join(e.backend.LXCPath(), raw, "config"))
	if err != nil || !strings.Contains(string(cfg), "lxc.cgroup2.memory.max = 268435456\n") ||
		strings.Count(string(cfg), "lxc.cgroup2.memory.max") != 1 {
		t.Errorf("saved config does not hold exactly the new memory.max:\n%s", cfg)
	}

	// Delete keeping volumes; a new container with the same name adopts the data.
	id, err = e.svc.Delete(ctx, name, true, true)
	e.mustSucceed(t, "delete (keep volumes)", id, err, 3*time.Minute)
	if _, err := os.Stat(filepath.Join(hostPath, "state")); err != nil {
		t.Fatalf("kept volume lost its data: %v", err)
	}
	id, err = e.svc.Create(ctx, createReq)
	e.mustSucceed(t, "re-create", id, err, 15*time.Minute)
	id, err = e.svc.Start(ctx, name)
	e.mustSucceed(t, "start again", id, err, 3*time.Minute)
	if got := strings.TrimSpace(execOK(t, e.backend, name, "cat", "/srv/data/state")); got != "vol-before" {
		t.Errorf("adopted volume content = %q, want vol-before", got)
	}

	// Delete everything.
	id, err = e.svc.Delete(ctx, name, true, false)
	e.mustSucceed(t, "delete", id, err, 3*time.Minute)
	testutil.AssertNoLeftovers(t, raw)
}
