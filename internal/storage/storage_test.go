package storage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/execx"
)

var zfsPool = core.StorageConfig{Name: "local-zfs", Type: core.StorageZFS, Dataset: "tank/arilbox"}

func cname(t *testing.T, s string) core.ContainerName {
	t.Helper()
	n, err := core.ParseContainerName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// fakeZFS answers zfs list from a set of existing datasets and records the rest.
func fakeZFS(existing ...string) *execx.Recorder {
	set := map[string]bool{}
	for _, d := range existing {
		set[d] = true
	}
	return execx.NewRecorder(func(s execx.Spec) execx.Result {
		if s.Args[0] == "list" {
			ds := s.Args[len(s.Args)-1]
			if !set[ds] {
				return execx.Result{Err: &execx.Error{Program: execx.Zfs, ExitCode: 1,
					StderrTail: "cannot open '" + ds + "': dataset does not exist"}}
			}
		}
		return execx.Result{}
	})
}

func args(r *execx.Recorder) [][]string {
	var out [][]string
	for _, s := range r.Specs() {
		if s.Program != execx.Zfs {
			panic("non-zfs program")
		}
		out = append(out, s.Args)
	}
	return out
}

func TestBuilders(t *testing.T) {
	tests := []struct {
		name string
		spec execx.Spec
		want []string
	}{
		{"list", zfsListSpec("tank/arilbox"), []string{"list", "-H", "-o", "name", "--", "tank/arilbox"}},
		{"create parents", zfsCreateParentsSpec("tank/arilbox/containers", "canmount=off"),
			[]string{"create", "-p", "-o", "canmount=off", "--", "tank/arilbox/containers"}},
		{"create", zfsCreateSpec("tank/arilbox/containers/web", "/var/lib/lxc/web/rootfs"),
			[]string{"create", "-o", "mountpoint=/var/lib/lxc/web/rootfs", "--", "tank/arilbox/containers/web"}},
		{"destroy", zfsDestroySpec("tank/arilbox/containers/web"), []string{"destroy", "-r", "--", "tank/arilbox/containers/web"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.spec.Program != execx.Zfs {
				t.Errorf("program = %v", tt.spec.Program)
			}
			if diff := cmp.Diff(tt.want, tt.spec.Args); diff != "" {
				t.Errorf("args (-want +got):\n%s", diff)
			}
		})
	}
}

func TestEnsureRootsCreatesMissing(t *testing.T) {
	rec := fakeZFS("tank")
	dirPath := filepath.Join(t.TempDir(), "dirpool")
	m := New(rec, []core.StorageConfig{zfsPool, {Name: "local-dir", Type: core.StorageDir, Path: dirPath}})
	if err := m.EnsureRoots(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"list", "-H", "-o", "name", "--", "tank"},
		{"list", "-H", "-o", "name", "--", "tank/arilbox"},
		{"create", "-p", "--", "tank/arilbox"},
		{"list", "-H", "-o", "name", "--", "tank/arilbox/containers"},
		{"create", "-p", "-o", "canmount=off", "--", "tank/arilbox/containers"},
		{"list", "-H", "-o", "name", "--", "tank/arilbox/volumes"},
		{"create", "-p", "-o", "canmount=off", "--", "tank/arilbox/volumes"},
		{"list", "-H", "-o", "name", "--", "tank/arilbox/templates"},
		{"create", "-p", "-o", "canmount=off", "--", "tank/arilbox/templates"},
	}
	if diff := cmp.Diff(want, args(rec)); diff != "" {
		t.Errorf("zfs calls (-want +got):\n%s", diff)
	}
}

func TestEnsureRootsExistingDoesNothing(t *testing.T) {
	rec := fakeZFS("tank", "tank/arilbox", "tank/arilbox/containers", "tank/arilbox/volumes", "tank/arilbox/templates")
	if err := New(rec, []core.StorageConfig{zfsPool}).EnsureRoots(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, a := range args(rec) {
		if a[0] != "list" {
			t.Errorf("unexpected zfs %v", a)
		}
	}
}

func TestEnsureRootsNeverCreatesZpool(t *testing.T) {
	rec := fakeZFS()
	err := New(rec, []core.StorageConfig{zfsPool}).EnsureRoots(context.Background())
	if !errors.Is(err, ErrZpoolMissing) {
		t.Fatalf("error = %v, want ErrZpoolMissing", err)
	}
	if n := len(rec.Specs()); n != 1 {
		t.Errorf("%d zfs calls, want only the pool check", n)
	}
}

func TestCreateContainerFS(t *testing.T) {
	ctx := context.Background()
	rec := fakeZFS("tank/arilbox/containers")
	m := New(rec, []core.StorageConfig{zfsPool})
	if err := m.CreateContainerFS(ctx, "local-zfs", cname(t, "web"), "/var/lib/lxc/web/rootfs"); err != nil {
		t.Fatal(err)
	}
	got := args(rec)
	if diff := cmp.Diff([]string{"create", "-o", "mountpoint=/var/lib/lxc/web/rootfs", "--", "tank/arilbox/containers/web"}, got[len(got)-1]); diff != "" {
		t.Errorf("create args (-want +got):\n%s", diff)
	}

	exists := fakeZFS("tank/arilbox/containers/web")
	err := New(exists, []core.StorageConfig{zfsPool}).CreateContainerFS(ctx, "local-zfs", cname(t, "web"), "/var/lib/lxc/web/rootfs")
	if !errors.Is(err, ErrDatasetExists) {
		t.Errorf("existing dataset error = %v, want ErrDatasetExists", err)
	}
}

func TestCreateContainerFSRejects(t *testing.T) {
	ctx := context.Background()
	m := New(fakeZFS(), []core.StorageConfig{zfsPool, {Name: "local-dir", Type: core.StorageDir, Path: "/srv"}})
	tests := []struct {
		name, pool, mount string
		cname             core.ContainerName
		wantErr           error
	}{
		{"unknown pool", "nope", "/x", cname(t, "web"), ErrPoolNotFound},
		{"dir pool", "local-dir", "/x", cname(t, "web"), ErrNotImplemented},
		{"zero name", "local-zfs", "/x", core.ContainerName{}, core.ErrInvalidName},
		{"relative mount", "local-zfs", "rel/path", cname(t, "web"), nil},
		{"unclean mount", "local-zfs", "/var/lib/lxc/../x", cname(t, "web"), nil},
		{"comma mount", "local-zfs", "/x,canmount=off", cname(t, "web"), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := m.CreateContainerFS(ctx, tt.pool, tt.cname, tt.mount)
			if err == nil {
				t.Fatal("accepted")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestDestroyContainerFS(t *testing.T) {
	ctx := context.Background()
	rec := fakeZFS("tank/arilbox/containers/web")
	m := New(rec, []core.StorageConfig{zfsPool})
	if err := m.DestroyContainerFS(ctx, "local-zfs", cname(t, "web")); err != nil {
		t.Fatal(err)
	}
	got := args(rec)
	if diff := cmp.Diff([]string{"destroy", "-r", "--", "tank/arilbox/containers/web"}, got[len(got)-1]); diff != "" {
		t.Errorf("destroy args (-want +got):\n%s", diff)
	}

	missing := fakeZFS()
	if err := New(missing, []core.StorageConfig{zfsPool}).DestroyContainerFS(ctx, "local-zfs", cname(t, "web")); err != nil {
		t.Errorf("missing dataset error = %v, want nil", err)
	}
	for _, a := range args(missing) {
		if a[0] == "destroy" {
			t.Error("destroy called for missing dataset")
		}
	}
}

func TestExistsPropagatesOtherErrors(t *testing.T) {
	boom := errors.New("zfs broken")
	rec := execx.NewRecorder(func(execx.Spec) execx.Result { return execx.Result{Err: boom} })
	_, err := New(rec, []core.StorageConfig{zfsPool}).ContainerFSExists(context.Background(), "local-zfs", cname(t, "web"))
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want underlying error", err)
	}
}

func TestUnavailablePool(t *testing.T) {
	ctx := context.Background()
	other := core.StorageConfig{Name: "other", Type: core.StorageZFS, Dataset: "data/arilbox"}
	rec := fakeZFS("data", "data/arilbox", "data/arilbox/containers", "data/arilbox/volumes", "data/arilbox/templates")
	m := New(rec, []core.StorageConfig{zfsPool, other})
	if err := m.EnsureRoots(ctx); !errors.Is(err, ErrZpoolMissing) {
		t.Fatalf("EnsureRoots error = %v, want ErrZpoolMissing", err)
	}
	err := m.CreateContainerFS(ctx, "local-zfs", cname(t, "web"), "/var/lib/lxc/web/rootfs")
	if !errors.Is(err, ErrPoolUnavailable) || !strings.Contains(err.Error(), `ZFS pool "tank" is not imported`) {
		t.Fatalf("create on missing pool: %v", err)
	}
	if err := m.CanHostContainers("other"); err != nil {
		t.Fatalf("the healthy pool is unusable: %v", err)
	}
	only := New(fakeZFS(), []core.StorageConfig{zfsPool})
	_ = only.EnsureRoots(ctx)
	usage, err := only.Usage(ctx) // no zfs call for the unavailable pool
	if err != nil {
		t.Fatal(err)
	}
	if len(usage) != 1 || usage[0].Available || usage[0].Error == "" {
		t.Errorf("usage = %+v", usage)
	}

	// The zpool appears and the daemon prepares the pools again.
	rec2 := fakeZFS("tank", "data")
	m.run = rec2
	if err := m.EnsureRoots(ctx); err != nil {
		t.Fatalf("second EnsureRoots: %v", err)
	}
	if err := m.CanHostContainers("local-zfs"); err != nil {
		t.Errorf("pool still unavailable: %v", err)
	}
}

func TestPoolReasonHidesDetails(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("x: %w", ErrZpoolMissing), `ZFS pool "tank" is not imported`},
		{fmt.Errorf("x: %w", execx.ErrUnknownProgram), "zfs is not installed (package zfsutils-linux)"},
		{&execx.Error{Program: execx.Zfs, ExitCode: 1, StderrTail: "secret /path detail"}, "the pool could not be prepared; see the daemon log"},
	} {
		if got := poolReason(zfsPool, tc.err); got != tc.want {
			t.Errorf("poolReason(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
