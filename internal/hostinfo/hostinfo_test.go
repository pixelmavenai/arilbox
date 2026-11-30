package hostinfo

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"
)

func goodFS() fstest.MapFS {
	return fstest.MapFS{
		"proc/sys/kernel/hostname":  {Data: []byte("devbox\n")},
		"proc/sys/kernel/osrelease": {Data: []byte("6.12.48+deb13-amd64\n")},
		"proc/uptime":               {Data: []byte("3725.42 14000.10\n")},
		"proc/meminfo":              {Data: []byte("MemTotal:       32768000 kB\nMemFree:  100 kB\n")},
		"etc/os-release": {Data: []byte(`NAME="Debian GNU/Linux"
PRETTY_NAME="Debian GNU/Linux 13 (trixie)"
VERSION_ID="13"
`)},
	}
}

func TestRead(t *testing.T) {
	got, err := NewReaderFS(goodFS(), 8).Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := Info{
		Hostname:         "devbox",
		OS:               "Debian GNU/Linux 13 (trixie)",
		Kernel:           "6.12.48+deb13-amd64",
		UptimeSeconds:    3725,
		CPUCores:         8,
		MemoryTotalBytes: 32768000 * 1024,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Read (-want +got):\n%s", diff)
	}
}

func TestReadOSRelease(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"usr lib fallback", map[string]string{"usr/lib/os-release": "PRETTY_NAME='Alpine'\n"}, "Alpine"},
		{"unquoted", map[string]string{"etc/os-release": "PRETTY_NAME=Plain\n"}, "Plain"},
		{"missing everywhere", nil, "Linux"},
		{"no pretty name", map[string]string{"etc/os-release": "NAME=x\n"}, "Linux"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := goodFS()
			delete(fsys, "etc/os-release")
			for k, v := range tt.files {
				fsys[k] = &fstest.MapFile{Data: []byte(v)}
			}
			got, err := NewReaderFS(fsys, 1).Read(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got.OS != tt.want {
				t.Errorf("OS = %q, want %q", got.OS, tt.want)
			}
		})
	}
}

func TestReadErrors(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(fstest.MapFS)
		wantErr error
	}{
		{"missing hostname", func(f fstest.MapFS) { delete(f, "proc/sys/kernel/hostname") }, fs.ErrNotExist},
		{"empty kernel", func(f fstest.MapFS) { f["proc/sys/kernel/osrelease"].Data = []byte("\n") }, ErrParse},
		{"bad uptime", func(f fstest.MapFS) { f["proc/uptime"].Data = []byte("abc 1") }, ErrParse},
		{"negative uptime", func(f fstest.MapFS) { f["proc/uptime"].Data = []byte("-1 1") }, ErrParse},
		{"missing meminfo", func(f fstest.MapFS) { delete(f, "proc/meminfo") }, fs.ErrNotExist},
		{"no memtotal", func(f fstest.MapFS) { f["proc/meminfo"].Data = []byte("MemFree: 1 kB\n") }, ErrParse},
		{"bad memtotal unit", func(f fstest.MapFS) { f["proc/meminfo"].Data = []byte("MemTotal: 1 MB\n") }, ErrParse},
		{"bad memtotal value", func(f fstest.MapFS) { f["proc/meminfo"].Data = []byte("MemTotal: x kB\n") }, ErrParse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := goodFS()
			tt.mutate(fsys)
			_, err := NewReaderFS(fsys, 1).Read(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestReadCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewReaderFS(goodFS(), 1).Read(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestReadRealHost(t *testing.T) {
	info, err := NewReader().Read(context.Background())
	if err != nil {
		t.Skipf("real host files not readable: %v", err)
	}
	if info.Hostname == "" || info.Kernel == "" || info.CPUCores < 1 || info.MemoryTotalBytes == 0 {
		t.Errorf("implausible host info: %+v", info)
	}
}

func TestCapabilities(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  Capabilities
	}{
		{"none", nil, Capabilities{}},
		{"all", []string{"dev/zfs", "usr/sbin/zfs", "dev/nvidia0", "usr/bin/nvidia-smi", "dev/kvm", "sys/fs/cgroup/cgroup.controllers"},
			Capabilities{ZFS: true, NVIDIA: true, KVM: true, CgroupV2: true}},
		{"zfs tool without module", []string{"usr/sbin/zfs"}, Capabilities{}},
		{"nvidia device without tool", []string{"dev/nvidia0"}, Capabilities{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for _, f := range tt.files {
				fsys[f] = &fstest.MapFile{}
			}
			got, err := NewReaderFS(fsys, 1).Capabilities(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
