package hostinfo

import (
	"context"
	"io/fs"
)

// Capabilities reports optional host features (SPEC §7.2).
type Capabilities struct {
	ZFS      bool // /dev/zfs and the zfs tool present
	NVIDIA   bool // nvidia-smi present and /dev/nvidia0 exists (SPEC §10)
	KVM      bool // /dev/kvm exists (future VMs)
	CgroupV2 bool // unified cgroup hierarchy mounted
}

func (r *Reader) exists(name string) bool {
	_, err := fs.Stat(r.fsys, name)
	return err == nil
}

func (r *Reader) anyExists(names ...string) bool {
	for _, n := range names {
		if r.exists(n) {
			return true
		}
	}
	return false
}

// Capabilities checks for optional host features. It only looks at files;
// nothing is executed.
func (r *Reader) Capabilities(ctx context.Context) (Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return Capabilities{}, err
	}
	return Capabilities{
		ZFS:      r.exists("dev/zfs") && r.anyExists("usr/sbin/zfs", "sbin/zfs", "usr/bin/zfs"),
		NVIDIA:   r.exists("dev/nvidia0") && r.anyExists("usr/bin/nvidia-smi", "usr/sbin/nvidia-smi"),
		KVM:      r.exists("dev/kvm"),
		CgroupV2: r.exists("sys/fs/cgroup/cgroup.controllers"),
	}, nil
}
