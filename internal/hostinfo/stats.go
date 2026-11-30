package hostinfo

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

// Stats is current host usage (SPEC §7.2 GET /host/stats). Per-pool storage
// usage comes with the storage work in M4.
type Stats struct {
	CPUPercent           float64    // busy share of all CPUs over the sample interval, 0-100
	MemoryTotalBytes     uint64     // MemTotal
	MemoryAvailableBytes uint64     // MemAvailable
	Load                 [3]float64 // 1, 5 and 15 minute load averages
}

// Stats samples /proc/stat twice, interval apart, and reads memory and load.
func (r *Reader) Stats(ctx context.Context, interval time.Duration) (Stats, error) {
	a, err := r.cpuTimes()
	if err != nil {
		return Stats{}, err
	}
	t := time.NewTimer(interval)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return Stats{}, ctx.Err()
	case <-t.C:
	}
	b, err := r.cpuTimes()
	if err != nil {
		return Stats{}, err
	}
	var st Stats
	if total := b.total - a.total; total > 0 {
		busy := float64(total-(b.idle-a.idle)) / float64(total) * 100
		st.CPUPercent = min(max(busy, 0), 100)
	}
	mem, err := fs.ReadFile(r.fsys, "proc/meminfo")
	if err != nil {
		return Stats{}, fmt.Errorf("read /proc/meminfo: %w", err)
	}
	if st.MemoryTotalBytes, err = meminfoBytes(mem, "MemTotal"); err != nil {
		return Stats{}, err
	}
	if st.MemoryAvailableBytes, err = meminfoBytes(mem, "MemAvailable"); err != nil {
		return Stats{}, err
	}
	if st.Load, err = r.loadavg(); err != nil {
		return Stats{}, err
	}
	return st, nil
}

type cpuTimes struct{ total, idle uint64 }

// cpuTimes parses the aggregate "cpu" line of /proc/stat. Idle includes
// iowait; guest time is already counted in user and nice, so it is skipped.
func (r *Reader) cpuTimes() (cpuTimes, error) {
	b, err := fs.ReadFile(r.fsys, "proc/stat")
	if err != nil {
		return cpuTimes{}, fmt.Errorf("read /proc/stat: %w", err)
	}
	line, _, _ := bytes.Cut(b, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 8 || f[0] != "cpu" {
		return cpuTimes{}, fmt.Errorf("%w: /proc/stat first line %q", ErrParse, line)
	}
	var v [8]uint64 // user nice system idle iowait irq softirq steal
	for i := range v {
		if i+1 >= len(f) {
			break
		}
		n, err := strconv.ParseUint(f[i+1], 10, 64)
		if err != nil {
			return cpuTimes{}, fmt.Errorf("%w: /proc/stat value %q", ErrParse, f[i+1])
		}
		v[i] = n
	}
	var total uint64
	for _, n := range v {
		total += n
	}
	return cpuTimes{total: total, idle: v[3] + v[4]}, nil
}

func (r *Reader) loadavg() ([3]float64, error) {
	b, err := fs.ReadFile(r.fsys, "proc/loadavg")
	if err != nil {
		return [3]float64{}, fmt.Errorf("read /proc/loadavg: %w", err)
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return [3]float64{}, fmt.Errorf("%w: /proc/loadavg %q", ErrParse, b)
	}
	var out [3]float64
	for i := range out {
		if out[i], err = strconv.ParseFloat(f[i], 64); err != nil {
			return [3]float64{}, fmt.Errorf("%w: /proc/loadavg value %q", ErrParse, f[i])
		}
	}
	return out, nil
}

// meminfoBytes returns the "<key>: N kB" value of /proc/meminfo in bytes.
func meminfoBytes(b []byte, key string) (uint64, error) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), key+":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, fmt.Errorf("%w: %s line %q", ErrParse, key, sc.Text())
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: %s value %q", ErrParse, key, fields[0])
		}
		return kb * 1024, nil
	}
	return 0, fmt.Errorf("%w: no %s in /proc/meminfo", ErrParse, key)
}
