package containers

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestCreateWithGPUAndNesting(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.svc.o.GPUAvailable = func(context.Context) bool { return true }

	f.done(t)(f.svc.Create(ctx, CreateRequest{Name: cn(t, "ai"), GPU: true, GPUs: []int{1, 0}, Nesting: true}))
	spec, ok := f.mock.CreatedSpec(cn(t, "ai"))
	if !ok || !spec.GPU || !spec.Nesting || !slices.Equal(spec.GPUs, []int{1, 0}) {
		t.Errorf("backend spec = %+v", spec)
	}
	c, err := f.svc.Get(ctx, cn(t, "ai"))
	if err != nil || !c.GPU || !c.Nesting || !slices.Equal(c.GPUs, []int{1, 0}) {
		t.Errorf("container = %+v, %v", c, err)
	}

	// All GPUs: stored as an empty list, not null.
	f.done(t)(f.svc.Create(ctx, CreateRequest{Name: cn(t, "all"), GPU: true}))
	if c, _ := f.svc.Get(ctx, cn(t, "all")); c.GPUs == nil || len(c.GPUs) != 0 {
		t.Errorf("GPUs = %#v, want empty", c.GPUs)
	}

	f.svc.o.GPUAvailable = func(context.Context) bool { return false }
	if _, err := f.svc.Create(ctx, CreateRequest{Name: cn(t, "later"), GPU: true}); !errors.Is(err, ErrGPUUnavailable) {
		t.Errorf("GPU without NVIDIA: %v", err)
	}
}
