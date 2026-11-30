package vm

import (
	"context"
	"errors"
	"testing"
)

func TestUnsupported(t *testing.T) {
	var b VmBackend = Unsupported{}
	if _, err := b.List(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("List error = %v, want ErrUnsupported", err)
	}
}
