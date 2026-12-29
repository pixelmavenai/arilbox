package metrics

import (
	"context"
	"log/slog"
	"time"

	"github.com/pixelmavenai/arilbox/internal/hostinfo"
)

// HostSource reads the host's counters.
type HostSource interface {
	Counters(ctx context.Context) (hostinfo.Counters, error)
}

// GPUSource lists the host's GPUs (nvidia-smi).
type GPUSource interface {
	GPUs(ctx context.Context) ([]hostinfo.GPU, error)
}

// ContainerStat is a running container's cumulative counters.
type ContainerStat struct {
	Name        string
	CPUUsageNs  uint64
	MemoryBytes uint64
}

// ContainerSource lists the running managed containers' counters.
type ContainerSource interface {
	ContainerStats(ctx context.Context) ([]ContainerStat, error)
}

// Defaults for Options.
const (
	DefaultInterval  = time.Minute
	DefaultRetention = 24 * time.Hour
)

// Options configures a Sampler. GPUs may be nil (no GPU columns).
type Options struct {
	Host       HostSource
	GPUs       GPUSource
	Containers ContainerSource
	Store      *Store
	Log        *slog.Logger
	Interval   time.Duration    // 0: DefaultInterval
	Retention  time.Duration    // 0: DefaultRetention
	Now        func() time.Time // nil: time.Now
}

// Sampler takes a sample every Interval and prunes old ones. Rates (CPU)
// need two readings, so the first tick only records the baseline.
type Sampler struct {
	o        Options
	prevHost *hostinfo.Counters
	prevCont map[string]prevContainer
}

type prevContainer struct {
	usageNs uint64
	at      time.Time
}

// NewSampler returns a Sampler.
func NewSampler(o Options) *Sampler {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.Retention <= 0 {
		o.Retention = DefaultRetention
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Sampler{o: o, prevCont: map[string]prevContainer{}}
}

// Run samples until ctx is cancelled. Errors are logged; a bad tick never
// stops sampling.
func (s *Sampler) Run(ctx context.Context) {
	t := time.NewTicker(s.o.Interval)
	defer t.Stop()
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick(ctx)
		}
	}
}

// Tick takes one sample, writes it and prunes old samples.
func (s *Sampler) Tick(ctx context.Context) {
	now := s.o.Now()
	at := now.Truncate(time.Second)
	var host *HostSample
	if c, err := s.o.Host.Counters(ctx); err != nil {
		s.o.Log.WarnContext(ctx, "metrics: read host counters", slog.Any("error", err))
		s.prevHost = nil
	} else {
		if s.prevHost != nil {
			host = &HostSample{
				Time:             at,
				CPUPercent:       hostinfo.BusyPercent(*s.prevHost, c),
				MemoryUsedBytes:  c.MemoryTotalBytes - min(c.MemoryAvailableBytes, c.MemoryTotalBytes),
				MemoryTotalBytes: c.MemoryTotalBytes,
				Load1:            c.Load[0],
			}
			s.addGPU(ctx, host)
		}
		s.prevHost = &c
	}

	var conts []ContainerSample
	stats, err := s.o.Containers.ContainerStats(ctx)
	if err != nil {
		s.o.Log.WarnContext(ctx, "metrics: read container counters", slog.Any("error", err))
	}
	seen := make(map[string]prevContainer, len(stats))
	for _, st := range stats {
		cur := prevContainer{usageNs: st.CPUUsageNs, at: now}
		seen[st.Name] = cur
		prev, ok := s.prevCont[st.Name]
		// No rate without a previous reading, and none across a restart
		// (the counter starts again from zero).
		if !ok || st.CPUUsageNs < prev.usageNs || !now.After(prev.at) {
			continue
		}
		conts = append(conts, ContainerSample{
			Name:        st.Name,
			Time:        at,
			CPUCores:    float64(st.CPUUsageNs-prev.usageNs) / float64(now.Sub(prev.at).Nanoseconds()),
			MemoryBytes: st.MemoryBytes,
		})
	}
	if err == nil {
		s.prevCont = seen // a failed listing keeps the old baselines
	}

	if host != nil || len(conts) > 0 {
		if err := s.o.Store.Record(ctx, host, conts); err != nil {
			s.o.Log.WarnContext(ctx, "metrics: record", slog.Any("error", err))
		}
	}
	if err := s.o.Store.Prune(ctx, now.Add(-s.o.Retention)); err != nil {
		s.o.Log.WarnContext(ctx, "metrics: prune", slog.Any("error", err))
	}
}

// addGPU adds the mean utilization and the summed memory of all GPUs.
func (s *Sampler) addGPU(ctx context.Context, h *HostSample) {
	if s.o.GPUs == nil {
		return
	}
	gpus, err := s.o.GPUs.GPUs(ctx)
	if err != nil {
		s.o.Log.WarnContext(ctx, "metrics: read GPUs", slog.Any("error", err))
		return
	}
	if len(gpus) == 0 {
		return
	}
	var util float64
	var used, total uint64
	for _, g := range gpus {
		util += float64(g.UtilizationPercent)
		used += g.MemoryUsedBytes
		total += g.MemoryTotalBytes
	}
	util /= float64(len(gpus))
	h.GPUPercent, h.GPUMemoryUsedBytes, h.GPUMemoryTotalBytes = &util, &used, &total
}
