package arilxc_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
)

var fixedTime = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func mustName(t *testing.T, s string) core.ContainerName {
	t.Helper()
	n, err := core.ParseContainerName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func mustSnap(t *testing.T, s string) core.SnapshotName {
	t.Helper()
	n, err := core.ParseSnapshotName(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func newMock() *arilxc.Mock {
	return arilxc.NewMock(arilxc.WithClock(func() time.Time { return fixedTime }))
}

func TestMockLifecycle(t *testing.T) {
	ctx := context.Background()
	m := newMock()
	name := mustName(t, "web")
	spec := arilxc.CreateSpec{
		Name:     name,
		Template: arilxc.Template{Distro: "debian", Release: "13"},
		Limits:   arilxc.Limits{Cores: 2, MemoryMB: 1024},
		GPU:      true,
	}

	if err := m.Create(ctx, spec); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := m.Create(ctx, spec); !errors.Is(err, arilxc.ErrExists) {
		t.Fatalf("second Create error = %v, want ErrExists", err)
	}

	got, err := m.Info(ctx, name)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	want := arilxc.ContainerInfo{
		Name: "web", State: arilxc.StateStopped, IPv4: []string{}, IPv6: []string{},
		CreatedAt: fixedTime, Template: "debian/13", GPU: true,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Info after create (-want +got):\n%s", diff)
	}

	if err := m.Start(ctx, name); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ = m.Info(ctx, name)
	if got.State != arilxc.StateRunning || len(got.IPv4) != 1 || got.PID == 0 {
		t.Errorf("after Start: state=%s ipv4=%v pid=%d", got.State, got.IPv4, got.PID)
	}
	if err := m.Destroy(ctx, name); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Destroy running error = %v, want ErrWrongState", err)
	}
	if _, err := m.Exec(ctx, name, []string{"true"}); err != nil {
		t.Errorf("Exec running: %v", err)
	}

	if err := m.Stop(ctx, name, time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := m.Stop(ctx, name, time.Second); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Stop stopped error = %v, want ErrWrongState", err)
	}
	if _, err := m.Exec(ctx, name, []string{"true"}); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Exec stopped error = %v, want ErrWrongState", err)
	}

	if err := m.Destroy(ctx, name); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	if _, err := m.Info(ctx, name); !errors.Is(err, arilxc.ErrNotFound) {
		t.Errorf("Info after destroy error = %v, want ErrNotFound", err)
	}
}

func TestMockNotFound(t *testing.T) {
	ctx := context.Background()
	m := newMock()
	name := mustName(t, "ghost")
	snap := mustSnap(t, "s1")

	calls := map[string]func() error{
		"info":            func() error { _, err := m.Info(ctx, name); return err },
		"start":           func() error { return m.Start(ctx, name) },
		"stop":            func() error { return m.Stop(ctx, name, time.Second) },
		"kill":            func() error { return m.Kill(ctx, name) },
		"destroy":         func() error { return m.Destroy(ctx, name) },
		"set_limits":      func() error { return m.SetLimits(ctx, name, arilxc.Limits{}) },
		"snapshot":        func() error { return m.Snapshot(ctx, name, snap) },
		"restore":         func() error { return m.Restore(ctx, name, snap) },
		"delete_snapshot": func() error { return m.DeleteSnapshot(ctx, name, snap) },
		"list_snapshots":  func() error { _, err := m.ListSnapshots(ctx, name); return err },
		"exec":            func() error { _, err := m.Exec(ctx, name, nil); return err },
	}
	for op, call := range calls {
		t.Run(op, func(t *testing.T) {
			if err := call(); !errors.Is(err, arilxc.ErrNotFound) {
				t.Errorf("error = %v, want ErrNotFound", err)
			}
		})
	}
}

func TestMockSnapshots(t *testing.T) {
	ctx := context.Background()
	m := newMock()
	name := mustName(t, "db")
	s1 := mustSnap(t, "before")
	if err := m.Create(ctx, arilxc.CreateSpec{Name: name, Limits: arilxc.Limits{MemoryMB: 512}}); err != nil {
		t.Fatal(err)
	}
	if err := m.Snapshot(ctx, name, s1); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if err := m.Snapshot(ctx, name, s1); !errors.Is(err, arilxc.ErrSnapshotExists) {
		t.Fatalf("duplicate Snapshot error = %v, want ErrSnapshotExists", err)
	}
	if err := m.SetLimits(ctx, name, arilxc.Limits{MemoryMB: 4096}); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(ctx, name, s1); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if l, _ := m.Limits(name); l.MemoryMB != 512 {
		t.Errorf("after restore MemoryMB = %d, want 512", l.MemoryMB)
	}
	if err := m.Restore(ctx, name, mustSnap(t, "nope")); !errors.Is(err, arilxc.ErrSnapshotNotFound) {
		t.Errorf("Restore missing error = %v, want ErrSnapshotNotFound", err)
	}

	if err := m.Start(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(ctx, name, s1); !errors.Is(err, arilxc.ErrWrongState) {
		t.Errorf("Restore running error = %v, want ErrWrongState", err)
	}

	snaps, err := m.ListSnapshots(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]arilxc.SnapshotInfo{{Name: "before", CreatedAt: fixedTime}}, snaps); diff != "" {
		t.Errorf("ListSnapshots (-want +got):\n%s", diff)
	}
	if err := m.DeleteSnapshot(ctx, name, s1); err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	if snaps, _ := m.ListSnapshots(ctx, name); len(snaps) != 0 {
		t.Errorf("after delete got %d snapshots", len(snaps))
	}
}

func TestMockFailOnAndCancel(t *testing.T) {
	m := newMock()
	name := mustName(t, "x")
	boom := errors.New("boom")

	m.FailOn(arilxc.OpCreate, boom)
	if err := m.Create(context.Background(), arilxc.CreateSpec{Name: name}); !errors.Is(err, boom) {
		t.Fatalf("Create error = %v, want injected error", err)
	}
	m.FailOn(arilxc.OpCreate, nil)
	if err := m.Create(context.Background(), arilxc.CreateSpec{Name: name}); err != nil {
		t.Fatalf("Create after clearing: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.Start(ctx, name); !errors.Is(err, context.Canceled) {
		t.Fatalf("Start with cancelled ctx error = %v, want context.Canceled", err)
	}

	want := []arilxc.Op{arilxc.OpCreate, arilxc.OpCreate, arilxc.OpStart}
	if diff := cmp.Diff(want, m.Calls()); diff != "" {
		t.Errorf("Calls (-want +got):\n%s", diff)
	}
}

func TestMockCreateZeroName(t *testing.T) {
	err := newMock().Create(context.Background(), arilxc.CreateSpec{})
	if !errors.Is(err, core.ErrInvalidName) {
		t.Fatalf("error = %v, want ErrInvalidName", err)
	}
}

func TestMockListSortedAndIsolated(t *testing.T) {
	ctx := context.Background()
	m := newMock()
	for _, n := range []string{"c", "a", "b"} {
		if err := m.Create(ctx, arilxc.CreateSpec{Name: mustName(t, n)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Start(ctx, mustName(t, "a")); err != nil {
		t.Fatal(err)
	}
	list, err := m.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range list {
		names = append(names, c.Name)
	}
	if diff := cmp.Diff([]string{"a", "b", "c"}, names); diff != "" {
		t.Errorf("List order (-want +got):\n%s", diff)
	}
	// Mutating the returned slice must not affect the mock.
	list[0].IPv4[0] = "changed"
	info, _ := m.Info(ctx, mustName(t, "a"))
	if info.IPv4[0] == "changed" {
		t.Error("List returned shared slice")
	}
}

func TestMockConcurrent(t *testing.T) {
	ctx := context.Background()
	m := newMock()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			name := mustName(t, fmt.Sprintf("c%d", i))
			if err := m.Create(ctx, arilxc.CreateSpec{Name: name}); err != nil {
				t.Errorf("Create %s: %v", name, err)
				return
			}
			if err := m.Start(ctx, name); err != nil {
				t.Errorf("Start %s: %v", name, err)
			}
			if _, err := m.List(ctx); err != nil {
				t.Errorf("List: %v", err)
			}
			if err := m.Kill(ctx, name); err != nil {
				t.Errorf("Kill %s: %v", name, err)
			}
		})
	}
	wg.Wait()
	list, _ := m.List(ctx)
	if len(list) != 20 {
		t.Fatalf("got %d containers, want 20", len(list))
	}
	for _, c := range list {
		if c.State != arilxc.StateStopped {
			t.Errorf("%s state = %s, want stopped", c.Name, c.State)
		}
	}
}
