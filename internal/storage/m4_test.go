package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/execx"
)

// scriptZFS answers zfs commands from a table keyed by the joined args;
// "list -H -o name -- <ds>" is answered from the existing set. Unknown
// commands succeed with no output.
func scriptZFS(existing []string, answers map[string]execx.Result) *execx.Recorder {
	set := map[string]bool{}
	for _, d := range existing {
		set[d] = true
	}
	return execx.NewRecorder(func(s execx.Spec) execx.Result {
		key := strings.Join(s.Args, " ")
		if r, ok := answers[key]; ok {
			return r
		}
		if strings.HasPrefix(key, "list -H -o name -- ") {
			if ds := s.Args[len(s.Args)-1]; !set[ds] {
				return execx.Result{Err: &execx.Error{Program: execx.Zfs, ExitCode: 1, StderrTail: "cannot open '" + ds + "': dataset does not exist"}}
			}
		}
		return execx.Result{}
	})
}

func out(s string) execx.Result { return execx.Result{Output: execx.Output{Stdout: []byte(s)}} }

func zfsErr(stderr string) execx.Result {
	return execx.Result{Err: &execx.Error{Program: execx.Zfs, ExitCode: 1, StderrTail: stderr}}
}

func vname(t *testing.T, s string) core.VolumeName {
	t.Helper()
	v, err := core.ParseVolumeName(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func sname(t *testing.T, s string) core.SnapshotName {
	t.Helper()
	n, err := core.ParseSnapshotName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// mutating returns the recorded zfs calls that are not lists.
func mutating(r *execx.Recorder) [][]string {
	var res [][]string
	for _, a := range args(r) {
		if a[0] != "list" {
			res = append(res, a)
		}
	}
	return res
}

func TestSetQuota(t *testing.T) {
	ctx := context.Background()
	rec := scriptZFS(nil, map[string]execx.Result{
		"set refquota=1G -- tank/arilbox/containers/full": zfsErr("cannot set property for 'x': size is less than current used or reserved space"),
	})
	m := New(rec, []core.StorageConfig{zfsPool})
	if err := m.SetQuota(ctx, "local-zfs", cname(t, "web"), 10); err != nil {
		t.Fatal(err)
	}
	if err := m.SetQuota(ctx, "local-zfs", cname(t, "web"), 0); err != nil {
		t.Fatal(err)
	}
	if err := m.SetQuota(ctx, "local-zfs", cname(t, "full"), 1); !errors.Is(err, ErrQuotaBelowUsage) {
		t.Errorf("below usage: %v", err)
	}
	if err := m.SetQuota(ctx, "local-zfs", cname(t, "web"), -1); err == nil {
		t.Error("negative quota accepted")
	}
	want := [][]string{
		{"set", "refquota=10G", "--", "tank/arilbox/containers/web"},
		{"set", "refquota=none", "--", "tank/arilbox/containers/web"},
		{"set", "refquota=1G", "--", "tank/arilbox/containers/full"},
	}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("zfs calls (-want +got):\n%s", diff)
	}
}

func TestCreateVolumeNewAndAdopted(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	// The fake zfs does not mount, so prepare the mountpoints chownDir checks.
	for _, v := range []string{"data", "db"} {
		if err := os.MkdirAll(filepath.Join(dir, "web", v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rec := scriptZFS([]string{"tank/arilbox/volumes/web/db"}, nil)
	m := New(rec, []core.StorageConfig{zfsPool}, WithVolumesDir(dir))

	adopted, err := m.CreateVolume(ctx, "local-zfs", cname(t, "web"), VolumeSpec{Name: vname(t, "data"), SizeGB: 5}, os.Getuid(), os.Getgid())
	if err != nil || adopted {
		t.Fatalf("new volume: adopted=%v err=%v", adopted, err)
	}
	adopted, err = m.CreateVolume(ctx, "local-zfs", cname(t, "web"), VolumeSpec{Name: vname(t, "db")}, os.Getuid(), os.Getgid())
	if err != nil || !adopted {
		t.Fatalf("kept volume: adopted=%v err=%v", adopted, err)
	}
	want := [][]string{
		{"create", "-p", "-o", "canmount=off", "--", "tank/arilbox/volumes/web"},
		{"create", "-o", "refquota=5G", "-o", "mountpoint=" + dir + "/web/data", "--", "tank/arilbox/volumes/web/data"},
		{"create", "-p", "-o", "canmount=off", "--", "tank/arilbox/volumes/web"},
		{"set", "mountpoint=" + dir + "/web/db", "--", "tank/arilbox/volumes/web/db"},
		{"set", "refquota=none", "--", "tank/arilbox/volumes/web/db"},
	}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("zfs calls (-want +got):\n%s", diff)
	}
	if got := m.VolumePath(cname(t, "web"), vname(t, "data")); got != filepath.Join(dir, "web", "data") {
		t.Errorf("VolumePath = %q", got)
	}
}

func TestCreateVolumeChecks(t *testing.T) {
	ctx := context.Background()
	m := New(scriptZFS(nil, nil), []core.StorageConfig{zfsPool})
	if _, err := m.CreateVolume(ctx, "local-zfs", cname(t, "web"), VolumeSpec{Name: vname(t, "data")}, -1, -1); err == nil {
		t.Error("volume created without a volumes directory")
	}
	dir := t.TempDir()
	m = New(scriptZFS(nil, nil), []core.StorageConfig{zfsPool}, WithVolumesDir(dir))
	// The mountpoint is a symlink: never chown through it.
	if err := os.MkdirAll(filepath.Join(dir, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "web", "data")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreateVolume(ctx, "local-zfs", cname(t, "web"), VolumeSpec{Name: vname(t, "data")}, os.Getuid(), os.Getgid()); err == nil {
		t.Error("chown through a symlinked mountpoint")
	}
	if _, err := m.CreateVolume(ctx, "nope", cname(t, "web"), VolumeSpec{Name: vname(t, "data")}, -1, -1); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("unknown pool: %v", err)
	}
}

func TestVolumesAndDestroy(t *testing.T) {
	ctx := context.Background()
	rec := scriptZFS([]string{"tank/arilbox/volumes/web"}, map[string]execx.Result{
		"list -H -p -r -d 1 -s name -o name,refquota,used,mountpoint -- tank/arilbox/volumes/web": out(
			"tank/arilbox/volumes/web\t0\t2048\tnone\n" +
				"tank/arilbox/volumes/web/data\t5368709120\t1024\t/v/web/data\n" +
				"tank/arilbox/volumes/web/logs\t0\t4096\t/v/web/logs\n"),
	})
	m := New(rec, []core.StorageConfig{zfsPool})
	vols, err := m.Volumes(ctx, "local-zfs", cname(t, "web"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Volume{
		{Name: "data", SizeGB: 5, UsedBytes: 1024, HostPath: "/v/web/data"},
		{Name: "logs", SizeGB: 0, UsedBytes: 4096, HostPath: "/v/web/logs"},
	}
	if diff := cmp.Diff(want, vols); diff != "" {
		t.Errorf("volumes (-want +got):\n%s", diff)
	}
	if vols, err := m.Volumes(ctx, "local-zfs", cname(t, "none")); err != nil || len(vols) != 0 {
		t.Errorf("container without volumes: %v %v", vols, err)
	}
	if err := m.DestroyVolumes(ctx, "local-zfs", cname(t, "web")); err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyVolumes(ctx, "local-zfs", cname(t, "none")); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([][]string{{"destroy", "-r", "--", "tank/arilbox/volumes/web"}}, mutating(rec)); diff != "" {
		t.Errorf("destroy calls (-want +got):\n%s", diff)
	}
}

const snapList = "list -H -p -t snapshot -d 1 -s createtxg -o name,createtxg,creation,used -- tank/arilbox/containers/web"

func snapFake(extra map[string]execx.Result) *execx.Recorder {
	answers := map[string]execx.Result{
		snapList: out("tank/arilbox/containers/web@one\t100\t1764489600\t1000\n" +
			"tank/arilbox/containers/web@two\t200\t1764489700\t2000\n" +
			"tank/arilbox/containers/web@three\t300\t1764489800\t0\n"),
		"list -H -t snapshot -r -o name -- tank/arilbox/volumes/web": out("tank/arilbox/volumes/web/data@one\ntank/arilbox/volumes/web/data@three\n"),
		"list -H -p -r -d 1 -s name -o name,refquota,used,mountpoint -- tank/arilbox/volumes/web": out(
			"tank/arilbox/volumes/web\t0\t0\tnone\ntank/arilbox/volumes/web/data\t0\t0\t/v/web/data\n"),
	}
	for k, v := range extra {
		answers[k] = v
	}
	return scriptZFS([]string{"tank/arilbox/volumes/web"}, answers)
}

func TestSnapshotsList(t *testing.T) {
	m := New(snapFake(nil), []core.StorageConfig{zfsPool})
	got, err := m.Snapshots(context.Background(), "local-zfs", cname(t, "web"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Snapshot{
		{Name: "one", CreatedAt: time.Unix(1764489600, 0).UTC(), UsedBytes: 1000, Volumes: []string{"data"}, txg: 100},
		{Name: "two", CreatedAt: time.Unix(1764489700, 0).UTC(), UsedBytes: 2000, Volumes: []string{}, txg: 200},
		{Name: "three", CreatedAt: time.Unix(1764489800, 0).UTC(), UsedBytes: 0, Volumes: []string{"data"}, txg: 300},
	}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(Snapshot{})); diff != "" {
		t.Errorf("snapshots (-want +got):\n%s", diff)
	}
}

func TestCreateSnapshot(t *testing.T) {
	ctx := context.Background()
	rec := snapFake(map[string]execx.Result{
		"snapshot -- tank/arilbox/containers/web@one": zfsErr("cannot create snapshot 'tank/arilbox/containers/web@one': dataset already exists"),
	})
	m := New(rec, []core.StorageConfig{zfsPool})
	if err := m.CreateSnapshot(ctx, "local-zfs", cname(t, "web"), sname(t, "four"), true); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateSnapshot(ctx, "local-zfs", cname(t, "web"), sname(t, "five"), false); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateSnapshot(ctx, "local-zfs", cname(t, "web"), sname(t, "one"), false); !errors.Is(err, ErrSnapshotExists) {
		t.Errorf("existing: %v", err)
	}
	want := [][]string{
		{"snapshot", "--", "tank/arilbox/containers/web@four", "tank/arilbox/volumes/web/data@four"},
		{"snapshot", "--", "tank/arilbox/containers/web@five"},
		{"snapshot", "--", "tank/arilbox/containers/web@one"},
	}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("zfs calls (-want +got):\n%s", diff)
	}
}

func TestRollback(t *testing.T) {
	ctx := context.Background()
	rec := snapFake(nil)
	m := New(rec, []core.StorageConfig{zfsPool})

	err := m.Rollback(ctx, "local-zfs", cname(t, "web"), sname(t, "one"), false)
	var nl *NotLatestError
	if !errors.As(err, &nl) || nl.Snapshot != "one" || !cmp.Equal(nl.Newer, []string{"two", "three"}) {
		t.Fatalf("rollback to an older snapshot without discard = %v", err)
	}
	if len(mutating(rec)) != 0 {
		t.Fatal("refused rollback still ran zfs")
	}
	if newer, err := m.NewerSnapshots(ctx, "local-zfs", cname(t, "web"), sname(t, "two")); err != nil || !cmp.Equal(newer, []string{"three"}) {
		t.Errorf("NewerSnapshots = %v %v", newer, err)
	}
	if err := m.Rollback(ctx, "local-zfs", cname(t, "web"), sname(t, "nope"), true); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("unknown snapshot: %v", err)
	}
	if err := m.Rollback(ctx, "local-zfs", cname(t, "web"), sname(t, "three"), false); err != nil {
		t.Fatalf("latest: %v", err)
	}
	if err := m.Rollback(ctx, "local-zfs", cname(t, "web"), sname(t, "one"), true); err != nil {
		t.Fatalf("discard newer: %v", err)
	}
	want := [][]string{
		{"rollback", "--", "tank/arilbox/containers/web@three"},
		{"rollback", "--", "tank/arilbox/volumes/web/data@three"},
		{"rollback", "-r", "--", "tank/arilbox/containers/web@one"},
		{"rollback", "-r", "--", "tank/arilbox/volumes/web/data@one"},
	}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("zfs calls (-want +got):\n%s", diff)
	}
}

func TestDeleteSnapshot(t *testing.T) {
	ctx := context.Background()
	rec := snapFake(nil)
	m := New(rec, []core.StorageConfig{zfsPool})
	if err := m.DeleteSnapshot(ctx, "local-zfs", cname(t, "web"), sname(t, "one")); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteSnapshot(ctx, "local-zfs", cname(t, "web"), sname(t, "two")); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteSnapshot(ctx, "local-zfs", cname(t, "web"), sname(t, "nope")); !errors.Is(err, ErrSnapshotNotFound) {
		t.Errorf("unknown: %v", err)
	}
	want := [][]string{
		{"destroy", "--", "tank/arilbox/containers/web@one"},
		{"destroy", "--", "tank/arilbox/volumes/web/data@one"},
		{"destroy", "--", "tank/arilbox/containers/web@two"},
	}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("zfs calls (-want +got):\n%s", diff)
	}
}

func TestUsageAndDiskUsed(t *testing.T) {
	ctx := context.Background()
	dirPath := t.TempDir()
	rec := scriptZFS(nil, map[string]execx.Result{
		"list -H -p -o used,avail -- tank/arilbox":          out("1000\t9000\n"),
		"list -H -p -o used -- tank/arilbox/containers/web": out("4242\n"),
	})
	m := New(rec, []core.StorageConfig{zfsPool, {Name: "a-dir", Type: core.StorageDir, Path: dirPath}})
	u, err := m.Usage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(u) != 2 || u[0].Name != "a-dir" || u[0].AvailableBytes == 0 ||
		u[1] != (PoolUsage{Name: "local-zfs", Type: "zfs", Available: true, UsedBytes: 1000, AvailableBytes: 9000}) {
		t.Errorf("Usage = %+v", u)
	}
	if n, err := m.DiskUsed(ctx, "local-zfs", cname(t, "web")); err != nil || n != 4242 {
		t.Errorf("DiskUsed = %d, %v", n, err)
	}
}
