package arilxc

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pixelmavenai/arilbox/internal/core"
)

// Op names a ContainerBackend method, used to inject errors into a Mock.
type Op string

// Operations that can fail on demand in a Mock.
const (
	OpList           Op = "list"
	OpInfo           Op = "info"
	OpCreate         Op = "create"
	OpStart          Op = "start"
	OpStop           Op = "stop"
	OpKill           Op = "kill"
	OpDestroy        Op = "destroy"
	OpSetLimits      Op = "set_limits"
	OpSnapshot       Op = "snapshot"
	OpRestore        Op = "restore"
	OpDeleteSnapshot Op = "delete_snapshot"
	OpListSnapshots  Op = "list_snapshots"
	OpExec           Op = "exec"
)

// ExecFunc produces the output of Mock.Exec.
type ExecFunc func(name core.ContainerName, cmd []string) (ExecOutput, error)

// Mock is an in-memory ContainerBackend for tests. It is safe for concurrent use.
// The zero value is not usable; create one with NewMock.
type Mock struct {
	mu          sync.Mutex
	now         func() time.Time
	exec        ExecFunc
	containers  map[string]*mockContainer
	fail        map[Op]error
	calls       []Op
	nextIP      int
	lastConsole *MockConsole
}

type mockContainer struct {
	info      ContainerInfo
	limits    Limits
	snapshots []mockSnapshot
}

type mockSnapshot struct {
	info   SnapshotInfo
	limits Limits
}

var _ ContainerBackend = (*Mock)(nil)

// MockOption configures a Mock.
type MockOption func(*Mock)

// WithClock sets the time source used for created_at timestamps.
func WithClock(now func() time.Time) MockOption {
	return func(m *Mock) { m.now = now }
}

// WithExec sets the function that answers Exec calls. By default Exec returns
// empty output with exit code 0.
func WithExec(f ExecFunc) MockOption {
	return func(m *Mock) { m.exec = f }
}

// NewMock returns an empty Mock.
func NewMock(opts ...MockOption) *Mock {
	m := &Mock{
		now:        func() time.Time { return time.Now().UTC() },
		containers: make(map[string]*mockContainer),
		fail:       make(map[Op]error),
	}
	for _, o := range opts {
		o(m)
	}
	return m
}

// FailOn makes every call to op return err until cleared with FailOn(op, nil).
func (m *Mock) FailOn(op Op, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err == nil {
		delete(m.fail, op)
		return
	}
	m.fail[op] = err
}

// Calls returns the operations called so far, in order.
func (m *Mock) Calls() []Op {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

// Limits returns the current limits of a container (for test assertions).
func (m *Mock) Limits(name core.ContainerName) (Limits, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.containers[name.String()]
	if !ok {
		return Limits{}, false
	}
	return c.limits, true
}

// begin records the call, checks ctx and injected errors. Caller holds m.mu.
func (m *Mock) begin(ctx context.Context, op Op) error {
	m.calls = append(m.calls, op)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.fail[op]; err != nil {
		return fmt.Errorf("mock %s: %w", op, err)
	}
	return nil
}

// get returns the named container or ErrNotFound. Caller holds m.mu.
func (m *Mock) get(name core.ContainerName) (*mockContainer, error) {
	c, ok := m.containers[name.String()]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return c, nil
}

func cloneInfo(i ContainerInfo) ContainerInfo {
	i.IPv4 = slices.Clone(i.IPv4)
	i.IPv6 = slices.Clone(i.IPv6)
	return i
}

func wrongState(name core.ContainerName, op Op, s State) error {
	return fmt.Errorf("%w: cannot %s %s while %s", ErrWrongState, op, name, s)
}

// List returns all containers sorted by name.
func (m *Mock) List(ctx context.Context) ([]ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpList); err != nil {
		return nil, err
	}
	out := make([]ContainerInfo, 0, len(m.containers))
	for _, c := range m.containers {
		out = append(out, cloneInfo(c.info))
	}
	slices.SortFunc(out, func(a, b ContainerInfo) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Info returns one container.
func (m *Mock) Info(ctx context.Context, name core.ContainerName) (ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpInfo); err != nil {
		return ContainerInfo{}, err
	}
	c, err := m.get(name)
	if err != nil {
		return ContainerInfo{}, err
	}
	return cloneInfo(c.info), nil
}

// Create adds a stopped container.
func (m *Mock) Create(ctx context.Context, spec CreateSpec) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpCreate); err != nil {
		return err
	}
	if spec.Name.IsZero() {
		return fmt.Errorf("%w: empty container name", core.ErrInvalidName)
	}
	if _, ok := m.containers[spec.Name.String()]; ok {
		return fmt.Errorf("%w: %s", ErrExists, spec.Name)
	}
	m.containers[spec.Name.String()] = &mockContainer{
		info: ContainerInfo{
			Name:      spec.Name.String(),
			State:     StateStopped,
			IPv4:      []string{},
			IPv6:      []string{},
			CreatedAt: m.now(),
			Template:  spec.Template.String(),
			GPU:       spec.GPU,
		},
		limits: spec.Limits,
	}
	return nil
}

// Start moves a stopped container to running and assigns it a fake IPv4 address.
func (m *Mock) Start(ctx context.Context, name core.ContainerName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpStart); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	if c.info.State != StateStopped {
		return wrongState(name, OpStart, c.info.State)
	}
	m.nextIP++
	c.info.State = StateRunning
	c.info.PID = 10000 + m.nextIP
	c.info.IPv4 = []string{fmt.Sprintf("10.88.0.%d", 1+m.nextIP%253)}
	return nil
}

// Stop moves a running container to stopped; stopping a stopped container
// succeeds. The timeout is ignored.
func (m *Mock) Stop(ctx context.Context, name core.ContainerName, _ time.Duration) error {
	return m.stop(ctx, OpStop, name)
}

// Kill moves a running container to stopped.
func (m *Mock) Kill(ctx context.Context, name core.ContainerName) error {
	return m.stop(ctx, OpKill, name)
}

func (m *Mock) stop(ctx context.Context, op Op, name core.ContainerName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, op); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	if c.info.State == StateStopped {
		return nil // idempotent, like the real backend
	}
	c.info.State = StateStopped
	c.info.PID = 0
	c.info.IPv4 = []string{}
	c.info.IPv6 = []string{}
	return nil
}

// Destroy removes a stopped container and its snapshots.
func (m *Mock) Destroy(ctx context.Context, name core.ContainerName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpDestroy); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	if c.info.State != StateStopped {
		return wrongState(name, OpDestroy, c.info.State)
	}
	delete(m.containers, name.String())
	return nil
}

// SetLimits replaces a container's limits.
func (m *Mock) SetLimits(ctx context.Context, name core.ContainerName, limits Limits) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpSetLimits); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	c.limits = limits
	return nil
}

func findSnapshot(c *mockContainer, snap core.SnapshotName) int {
	return slices.IndexFunc(c.snapshots, func(s mockSnapshot) bool { return s.info.Name == snap.String() })
}

// Snapshot records a snapshot of the container's current limits.
func (m *Mock) Snapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpSnapshot); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	if findSnapshot(c, snap) >= 0 {
		return fmt.Errorf("%w: %s@%s", ErrSnapshotExists, name, snap)
	}
	c.snapshots = append(c.snapshots, mockSnapshot{
		info:   SnapshotInfo{Name: snap.String(), CreatedAt: m.now()},
		limits: c.limits,
	})
	return nil
}

// Restore rolls a stopped container back to a snapshot.
func (m *Mock) Restore(ctx context.Context, name core.ContainerName, snap core.SnapshotName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpRestore); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	if c.info.State != StateStopped {
		return wrongState(name, OpRestore, c.info.State)
	}
	i := findSnapshot(c, snap)
	if i < 0 {
		return fmt.Errorf("%w: %s@%s", ErrSnapshotNotFound, name, snap)
	}
	c.limits = c.snapshots[i].limits
	return nil
}

// DeleteSnapshot removes a snapshot.
func (m *Mock) DeleteSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpDeleteSnapshot); err != nil {
		return err
	}
	c, err := m.get(name)
	if err != nil {
		return err
	}
	i := findSnapshot(c, snap)
	if i < 0 {
		return fmt.Errorf("%w: %s@%s", ErrSnapshotNotFound, name, snap)
	}
	c.snapshots = slices.Delete(c.snapshots, i, i+1)
	return nil
}

// ListSnapshots returns a container's snapshots in creation order.
func (m *Mock) ListSnapshots(ctx context.Context, name core.ContainerName) ([]SnapshotInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpListSnapshots); err != nil {
		return nil, err
	}
	c, err := m.get(name)
	if err != nil {
		return nil, err
	}
	out := make([]SnapshotInfo, len(c.snapshots))
	for i, s := range c.snapshots {
		out[i] = s.info
	}
	return out, nil
}

// Exec runs cmd via the configured ExecFunc. The container must be running.
func (m *Mock) Exec(ctx context.Context, name core.ContainerName, cmd []string) (ExecOutput, error) {
	m.mu.Lock()
	if err := m.begin(ctx, OpExec); err != nil {
		m.mu.Unlock()
		return ExecOutput{}, err
	}
	c, err := m.get(name)
	if err != nil {
		m.mu.Unlock()
		return ExecOutput{}, err
	}
	if c.info.State != StateRunning {
		s := c.info.State
		m.mu.Unlock()
		return ExecOutput{}, wrongState(name, OpExec, s)
	}
	f := m.exec
	m.mu.Unlock()
	if f == nil {
		return ExecOutput{Stdout: []byte{}, Stderr: []byte{}}, nil
	}
	return f(name, slices.Clone(cmd))
}
