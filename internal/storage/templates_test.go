package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/core"
)

func TestTemplateLifecycleCommands(t *testing.T) {
	ctx := context.Background()
	tpl, v1 := cname(t, "app-runner-debian13"), sname(t, "v1")
	rec := scriptZFS(nil, nil)
	m := New(rec, []core.StorageConfig{zfsPool})
	if err := m.CreateTemplateFS(ctx, "local-zfs", tpl, "/var/lib/lxc/builder/rootfs"); err != nil {
		t.Fatal(err)
	}
	if err := m.SealTemplate(ctx, "local-zfs", tpl, v1); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"create", "-o", "mountpoint=/var/lib/lxc/builder/rootfs", "--", "tank/arilbox/templates/app-runner-debian13"},
		{"snapshot", "--", "tank/arilbox/templates/app-runner-debian13@v1"},
		{"set", "mountpoint=none", "--", "tank/arilbox/templates/app-runner-debian13"},
	}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}

func TestCloneContainerFS(t *testing.T) {
	ctx := context.Background()
	tpl, v1, web := cname(t, "app-runner-debian13"), sname(t, "v1"), cname(t, "web")
	origin := "tank/arilbox/templates/app-runner-debian13@v1"

	m := New(scriptZFS(nil, nil), []core.StorageConfig{zfsPool})
	if err := m.CloneContainerFS(ctx, "local-zfs", tpl, v1, web, "/var/lib/lxc/web/rootfs"); !errors.Is(err, ErrTemplateNotFound) {
		t.Errorf("missing template: %v", err)
	}

	m = New(scriptZFS([]string{origin, "tank/arilbox/containers/web"}, nil), []core.StorageConfig{zfsPool})
	if err := m.CloneContainerFS(ctx, "local-zfs", tpl, v1, web, "/var/lib/lxc/web/rootfs"); !errors.Is(err, ErrDatasetExists) {
		t.Errorf("existing dataset: %v", err)
	}

	rec := scriptZFS([]string{origin}, nil)
	m = New(rec, []core.StorageConfig{zfsPool})
	if err := m.CloneContainerFS(ctx, "local-zfs", tpl, v1, web, "relative"); err == nil {
		t.Error("relative mountpoint accepted")
	}
	if err := m.CloneContainerFS(ctx, "local-zfs", tpl, v1, web, "/var/lib/lxc/web/rootfs"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"clone", "-o", "mountpoint=/var/lib/lxc/web/rootfs", "--", origin, "tank/arilbox/containers/web"}}
	if diff := cmp.Diff(want, mutating(rec)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
	if ok, err := m.TemplateExists(ctx, "local-zfs", tpl, v1); !ok || err != nil {
		t.Errorf("TemplateExists = %v, %v", ok, err)
	}
	if ok, err := m.TemplateExists(ctx, "local-zfs", tpl, sname(t, "v2")); ok || err != nil {
		t.Errorf("TemplateExists(v2) = %v, %v", ok, err)
	}
}

func TestDestroyTemplate(t *testing.T) {
	ctx := context.Background()
	tpl := cname(t, "app-runner-debian13")
	rec := scriptZFS(nil, nil)
	if err := New(rec, []core.StorageConfig{zfsPool}).DestroyTemplate(ctx, "local-zfs", tpl); err != nil || len(mutating(rec)) != 0 {
		t.Errorf("missing template: %v, %v", err, mutating(rec))
	}
	rec = scriptZFS([]string{"tank/arilbox/templates/app-runner-debian13"}, nil)
	if err := New(rec, []core.StorageConfig{zfsPool}).DestroyTemplate(ctx, "local-zfs", tpl); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([][]string{{"destroy", "-r", "--", "tank/arilbox/templates/app-runner-debian13"}}, mutating(rec)); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
}
