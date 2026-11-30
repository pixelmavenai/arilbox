package arilxc

import (
	"bytes"
	"context"
	"io"
	"slices"
	"sync"

	"github.com/pixelmavenai/arilbox/internal/core"
)

// OpConsole is the Mock operation name for Console.
const OpConsole Op = "console"

// MockConsole is the Mock's terminal: everything written is echoed back to
// readers, like a terminal in echo mode with no shell attached.
type MockConsole struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
	sizes  []TermSize
}

func newMockConsole(size TermSize) *MockConsole {
	c := &MockConsole{sizes: []TermSize{size}}
	c.cond = sync.NewCond(&c.mu)
	return c
}

// Read blocks until echoed data is available; io.EOF after Close.
func (c *MockConsole) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for c.buf.Len() == 0 && !c.closed {
		c.cond.Wait()
	}
	if c.buf.Len() == 0 {
		return 0, io.EOF
	}
	return c.buf.Read(p)
}

// Write echoes p.
func (c *MockConsole) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	c.buf.Write(p)
	c.cond.Broadcast()
	return len(p), nil
}

// Close ends the session; pending and later Reads return io.EOF.
func (c *MockConsole) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.cond.Broadcast()
	return nil
}

// Resize records the new size.
func (c *MockConsole) Resize(size TermSize) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return io.ErrClosedPipe
	}
	c.sizes = append(c.sizes, size)
	return nil
}

// Sizes returns the initial size followed by every resize.
func (c *MockConsole) Sizes() []TermSize {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sizes)
}

// Closed reports whether Close was called.
func (c *MockConsole) Closed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Console opens an echo console. The container must be running. The most
// recent console is available from LastConsole.
func (m *Mock) Console(ctx context.Context, name core.ContainerName, size TermSize) (Console, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.begin(ctx, OpConsole); err != nil {
		return nil, err
	}
	c, err := m.get(name)
	if err != nil {
		return nil, err
	}
	if c.info.State != StateRunning {
		return nil, wrongState(name, OpConsole, c.info.State)
	}
	m.lastConsole = newMockConsole(size)
	return m.lastConsole, nil
}

// LastConsole returns the console opened most recently, or nil.
func (m *Mock) LastConsole() *MockConsole {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastConsole
}
