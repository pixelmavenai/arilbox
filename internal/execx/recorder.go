package execx

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

// Result is a scripted response for Recorder.
type Result struct {
	Output Output
	Err    error
}

// Recorder is a Runner for tests: it records every Spec and answers from a
// script. It is safe for concurrent use.
type Recorder struct {
	mu      sync.Mutex
	specs   []Spec
	respond func(Spec) Result
}

var _ Runner = (*Recorder)(nil)

// NewRecorder returns a Recorder that answers with respond (nil means always
// succeed with empty output).
func NewRecorder(respond func(Spec) Result) *Recorder {
	return &Recorder{respond: respond}
}

// Run records spec and returns the scripted result.
func (r *Recorder) Run(ctx context.Context, spec Spec) (Output, error) {
	r.mu.Lock()
	spec.Args = slices.Clone(spec.Args)
	r.specs = append(r.specs, spec)
	respond := r.respond
	r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Output{}, fmt.Errorf("%s: %w", spec.Program, err)
	}
	if respond == nil {
		return Output{}, nil
	}
	res := respond(spec)
	return res.Output, res.Err
}

// Specs returns the recorded specs in call order.
func (r *Recorder) Specs() []Spec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.specs)
}
