package metrics

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/hostinfo"
)

type fakeHost struct {
	c   []hostinfo.Counters
	i   int
	err error
}

func (f *fakeHost) Counters(context.Context) (hostinfo.Counters, error) {
	if f.err != nil {
		return hostinfo.Counters{}, f.err
	}
	c := f.c[min(f.i, len(f.c)-1)]
	f.i++
	return c, nil
}

type fakeGPUs []hostinfo.GPU

func (f fakeGPUs) GPUs(context.Context) ([]hostinfo.GPU, error) { return f, nil }

type fakeContainers struct {
	stats [][]ContainerStat
	i     int
}

func (f *fakeContainers) ContainerStats(context.Context) ([]ContainerStat, error) {
	s := f.stats[min(f.i, len(f.stats)-1)]
	f.i++
	return s, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newStore(t *testing.T) *Store {
	t.Helper()
	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewStore(conn)
}

const gib = 1 << 30

func TestSamplerRecordsRates(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	clk := &clock{t: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	host := &fakeHost{c: []hostinfo.Counters{
		{CPUTotal: 1000, CPUIdle: 800, MemoryTotalBytes: 8 * gib, MemoryAvailableBytes: 6 * gib, Load: [3]float64{0.5}},
		{CPUTotal: 2000, CPUIdle: 1550, MemoryTotalBytes: 8 * gib, MemoryAvailableBytes: 5 * gib, Load: [3]float64{1.5}},
	}}
	conts := &fakeContainers{stats: [][]ContainerStat{
		{{Name: "web", CPUUsageNs: 1e9, MemoryBytes: 100}, {Name: "db", CPUUsageNs: 5e9, MemoryBytes: 200}},
		// web used 30 s of CPU in 60 s (0.5 cores); db restarted (counter reset).
		{{Name: "web", CPUUsageNs: 31e9, MemoryBytes: 150}, {Name: "db", CPUUsageNs: 1e9, MemoryBytes: 300}},
	}}
	gpus := fakeGPUs{
		{UtilizationPercent: 40, MemoryUsedBytes: 1 * gib, MemoryTotalBytes: 24 * gib},
		{UtilizationPercent: 60, MemoryUsedBytes: 3 * gib, MemoryTotalBytes: 24 * gib},
	}
	s := NewSampler(Options{Host: host, GPUs: gpus, Containers: conts, Store: st, Now: clk.now})

	s.Tick(ctx) // baseline only
	if pts, _ := st.Host(ctx, ranges[0], clk.t); len(pts) != 0 {
		t.Fatalf("first tick recorded %+v", pts)
	}
	clk.t = clk.t.Add(time.Minute)
	s.Tick(ctx)

	pts, err := st.Host(ctx, ranges[0], clk.t)
	if err != nil || len(pts) != 1 {
		t.Fatalf("host points = %+v, %v", pts, err)
	}
	p := pts[0]
	if p.CPUPercent != 25 || p.MemoryUsedBytes != 3*gib || p.MemoryTotalBytes != 8*gib || p.Load1 != 1.5 {
		t.Errorf("host point = %+v", p)
	}
	if p.GPUPercent == nil || *p.GPUPercent != 50 || *p.GPUMemoryUsedBytes != 4*gib || *p.GPUMemoryTotalBytes != 48*gib {
		t.Errorf("gpu = %v %v %v", p.GPUPercent, p.GPUMemoryUsedBytes, p.GPUMemoryTotalBytes)
	}
	web, _ := st.Container(ctx, "web", ranges[0], clk.t)
	if len(web) != 1 || web[0].CPUCores != 0.5 || web[0].MemoryBytes != 150 {
		t.Errorf("web = %+v", web)
	}
	if db, _ := st.Container(ctx, "db", ranges[0], clk.t); len(db) != 0 {
		t.Errorf("db across a restart = %+v", db)
	}
}

func TestSamplerWithoutGPUAndHostError(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	clk := &clock{t: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	host := &fakeHost{c: []hostinfo.Counters{{CPUTotal: 10, MemoryTotalBytes: 1}, {CPUTotal: 20, MemoryTotalBytes: 1}}}
	s := NewSampler(Options{Host: host, Containers: &fakeContainers{stats: [][]ContainerStat{nil}}, Store: st, Now: clk.now})
	s.Tick(ctx)
	clk.t = clk.t.Add(time.Minute)
	s.Tick(ctx)
	pts, _ := st.Host(ctx, ranges[0], clk.t)
	if len(pts) != 1 || pts[0].GPUPercent != nil || pts[0].GPUMemoryTotalBytes != nil {
		t.Fatalf("points without GPU = %+v", pts)
	}
	// A failed read drops the baseline: the next good tick records nothing.
	host.err = errors.New("boom")
	clk.t = clk.t.Add(time.Minute)
	s.Tick(ctx)
	host.err = nil
	clk.t = clk.t.Add(time.Minute)
	s.Tick(ctx)
	if pts, _ := st.Host(ctx, ranges[0], clk.t); len(pts) != 1 {
		t.Errorf("points after an error = %d, want 1", len(pts))
	}
}

func TestStoreBucketsAndPrune(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	base := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for i := range 8 { // 8 minutes: two 4-minute buckets
		if err := st.Record(ctx, &HostSample{Time: base.Add(time.Duration(i) * time.Minute), CPUPercent: float64(i * 10), MemoryTotalBytes: 100},
			[]ContainerSample{{Name: "web", Time: base.Add(time.Duration(i) * time.Minute), CPUCores: float64(i), MemoryBytes: 10}}); err != nil {
			t.Fatal(err)
		}
	}
	now := base.Add(8 * time.Minute)
	r24, _ := ParseRange("24h")
	pts, err := st.Host(ctx, r24, now)
	if err != nil || len(pts) != 2 || pts[0].CPUPercent != 15 || pts[1].CPUPercent != 55 || !pts[1].Time.Equal(base.Add(4*time.Minute)) {
		t.Fatalf("24h buckets = %+v, %v", pts, err)
	}
	c, _ := st.Container(ctx, "web", r24, now)
	if len(c) != 2 || c[0].CPUCores != 1.5 {
		t.Errorf("container buckets = %+v", c)
	}
	r1, _ := ParseRange("")
	if pts, _ := st.Host(ctx, r1, now); len(pts) != 8 {
		t.Errorf("1h points = %d, want 8", len(pts))
	}
	if err := st.Prune(ctx, base.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if pts, _ := st.Host(ctx, r1, now); len(pts) != 2 {
		t.Errorf("after prune = %d, want 2", len(pts))
	}
	if c, _ := st.Container(ctx, "web", r1, now); len(c) != 2 {
		t.Errorf("container after prune = %d, want 2", len(c))
	}
}

func TestParseRange(t *testing.T) {
	for _, ok := range []string{"", "1h", "6h", "24h"} {
		if _, err := ParseRange(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"2h", "1d", "1H"} {
		if _, err := ParseRange(bad); !errors.Is(err, ErrInvalidRange) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, r := range ranges {
		if n := r.Span / r.Step; n > 360 {
			t.Errorf("%s has %d buckets", r.Name, n)
		}
	}
}
