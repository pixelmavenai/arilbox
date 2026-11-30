// Package vm defines the VmBackend interface for virtual machines. VMs are not
// part of v1 (SPEC §13); the only implementation is Unsupported. The future
// implementation drives Cloud Hypervisor over its Unix-socket REST API and is
// enabled only when /dev/kvm exists. No QEMU, ever.
package vm

import (
	"context"
	"errors"
)

// ErrUnsupported is returned by every VmBackend method in v1.
var ErrUnsupported = errors.New("virtual machines are not supported in this version")

// Info describes a virtual machine. It grows with the VM feature (M7).
type Info struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// VmBackend manages virtual machines. The method set mirrors ContainerBackend
// and will be extended in M7.
type VmBackend interface {
	List(ctx context.Context) ([]Info, error)
}

// Unsupported is the v1 VmBackend: every call returns ErrUnsupported.
type Unsupported struct{}

var _ VmBackend = Unsupported{}

// List always returns ErrUnsupported.
func (Unsupported) List(context.Context) ([]Info, error) { return nil, ErrUnsupported }
