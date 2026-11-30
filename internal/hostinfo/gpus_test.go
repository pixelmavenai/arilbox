package hostinfo

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/execx"
)

func TestParseGPUs(t *testing.T) {
	out := "0, NVIDIA GeForce RTX 3090, GPU-1234, 24576, 512, 7, 550.163.01\n" +
		"1, Tesla T4, GPU-abcd, 15360, 0, [N/A], 550.163.01\n\n"
	got, err := parseGPUs(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []GPU{
		{Index: 0, Name: "NVIDIA GeForce RTX 3090", UUID: "GPU-1234", MemoryTotalBytes: 24576 << 20, MemoryUsedBytes: 512 << 20, UtilizationPercent: 7, DriverVersion: "550.163.01"},
		{Index: 1, Name: "Tesla T4", UUID: "GPU-abcd", MemoryTotalBytes: 15360 << 20, DriverVersion: "550.163.01"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("(-want +got):\n%s", diff)
	}
	if got, err := parseGPUs(""); err != nil || len(got) != 0 || got == nil {
		t.Errorf("empty output = %#v, %v; want empty non-nil", got, err)
	}
	for _, bad := range []string{"0, a, b\n", "x, a, b, 1, 1, 1, d\n"} {
		if _, err := parseGPUs(bad); err == nil {
			t.Errorf("parseGPUs(%q) accepted bad input", bad)
		}
	}
}

type fakeRun struct {
	out  string
	err  error
	spec execx.Spec
}

func (f *fakeRun) Run(_ context.Context, s execx.Spec) (execx.Output, error) {
	f.spec = s
	return execx.Output{Stdout: []byte(f.out)}, f.err
}

func TestGPUQuery(t *testing.T) {
	ctx := context.Background()
	if got, err := (GPUQuery{}).GPUs(ctx); err != nil || len(got) != 0 {
		t.Errorf("nil runner = %v, %v", got, err)
	}
	missing := &fakeRun{err: execx.ErrUnknownProgram}
	if got, err := (GPUQuery{Run: missing}).GPUs(ctx); err != nil || len(got) != 0 {
		t.Errorf("no nvidia-smi = %v, %v", got, err)
	}
	r := &fakeRun{out: "0, GPU, GPU-1, 1024, 0, 0, 550\n"}
	got, err := (GPUQuery{Run: r}).GPUs(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("GPUs = %v, %v", got, err)
	}
	if r.spec.Program != execx.NvidiaSMI || !slices.Contains(r.spec.Args, "--format=csv,noheader,nounits") {
		t.Errorf("spec = %+v", r.spec)
	}
	failing := &fakeRun{err: &execx.Error{Program: execx.NvidiaSMI, ExitCode: 9}}
	if _, err := (GPUQuery{Run: failing}).GPUs(ctx); !errors.As(err, new(*execx.Error)) {
		t.Errorf("failing nvidia-smi error = %v", err)
	}
}
