// Package metrics records host and container samples once a minute and
// serves them, averaged into buckets, for the graphs (SPEC §17).
package metrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrInvalidRange is an unknown range name.
var ErrInvalidRange = errors.New("invalid metrics range")

// Range is a time span shown in a graph and its bucket size.
type Range struct {
	Name string
	Span time.Duration
	Step time.Duration
}

// Ranges are the supported graph spans. Each has at most 360 buckets.
var ranges = []Range{
	{"1h", time.Hour, time.Minute},
	{"6h", 6 * time.Hour, time.Minute},
	{"24h", 24 * time.Hour, 4 * time.Minute},
}

// ParseRange returns the Range named s ("1h", "6h" or "24h"; "" means 1h).
func ParseRange(s string) (Range, error) {
	if s == "" {
		s = "1h"
	}
	for _, r := range ranges {
		if r.Name == s {
			return r, nil
		}
	}
	return Range{}, fmt.Errorf("%w %q: use 1h, 6h or 24h", ErrInvalidRange, s)
}

// HostSample is one host sample.
type HostSample struct {
	Time                time.Time
	CPUPercent          float64
	MemoryUsedBytes     uint64
	MemoryTotalBytes    uint64
	Load1               float64
	GPUPercent          *float64 // nil without GPU
	GPUMemoryUsedBytes  *uint64
	GPUMemoryTotalBytes *uint64
}

// ContainerSample is one container sample.
type ContainerSample struct {
	Name        string
	Time        time.Time
	CPUCores    float64
	MemoryBytes uint64
}

// HostPoint is a bucket of host samples (means over the bucket).
type HostPoint struct {
	Time                time.Time `json:"t"`
	CPUPercent          float64   `json:"cpu_percent"`
	MemoryUsedBytes     uint64    `json:"memory_used_bytes"`
	MemoryTotalBytes    uint64    `json:"memory_total_bytes"`
	Load1               float64   `json:"load1"`
	GPUPercent          *float64  `json:"gpu_percent"`
	GPUMemoryUsedBytes  *uint64   `json:"gpu_memory_used_bytes"`
	GPUMemoryTotalBytes *uint64   `json:"gpu_memory_total_bytes"`
}

// ContainerPoint is a bucket of one container's samples.
type ContainerPoint struct {
	Time        time.Time `json:"t"`
	CPUCores    float64   `json:"cpu_cores"`
	MemoryBytes uint64    `json:"memory_bytes"`
}

// Store reads and writes the metrics tables.
type Store struct{ db *sql.DB }

// NewStore returns a Store on conn.
func NewStore(conn *sql.DB) *Store { return &Store{db: conn} }

// Record writes one host sample and the container samples taken with it, in
// one transaction. A sample at an existing time replaces it.
func (s *Store) Record(ctx context.Context, h *HostSample, cs []ContainerSample) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin metrics: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if h != nil {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO metrics_host
			(time, cpu_percent, memory_used_bytes, memory_total_bytes, load1, gpu_percent, gpu_memory_used_bytes, gpu_memory_total_bytes)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			h.Time.Unix(), h.CPUPercent, int64(h.MemoryUsedBytes), int64(h.MemoryTotalBytes), h.Load1,
			nullFloat(h.GPUPercent), nullUint(h.GPUMemoryUsedBytes), nullUint(h.GPUMemoryTotalBytes)); err != nil {
			return fmt.Errorf("record host metrics: %w", err)
		}
	}
	for _, c := range cs {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO metrics_container (name, time, cpu_cores, memory_bytes) VALUES (?, ?, ?, ?)`,
			c.Name, c.Time.Unix(), c.CPUCores, int64(c.MemoryBytes)); err != nil {
			return fmt.Errorf("record container metrics: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit metrics: %w", err)
	}
	return nil
}

// Prune deletes samples older than before.
func (s *Store) Prune(ctx context.Context, before time.Time) error {
	t := before.Unix()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM metrics_host WHERE time < ?`, t); err != nil {
		return fmt.Errorf("prune host metrics: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM metrics_container WHERE time < ?`, t); err != nil {
		return fmt.Errorf("prune container metrics: %w", err)
	}
	return nil
}

// Host returns the host samples of the last r.Span before now, averaged
// into r.Step buckets, oldest first. Buckets without samples are left out
// (the graph shows a gap).
func (s *Store) Host(ctx context.Context, r Range, now time.Time) ([]HostPoint, error) {
	step := int64(r.Step / time.Second)
	rows, err := s.db.QueryContext(ctx, `
		SELECT (time / ?) * ? AS b, AVG(cpu_percent), AVG(memory_used_bytes), MAX(memory_total_bytes), AVG(load1),
		       AVG(gpu_percent), AVG(gpu_memory_used_bytes), MAX(gpu_memory_total_bytes)
		FROM metrics_host WHERE time > ? AND time <= ? GROUP BY b ORDER BY b`,
		step, step, now.Add(-r.Span).Unix(), now.Unix())
	if err != nil {
		return nil, fmt.Errorf("query host metrics: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []HostPoint{}
	for rows.Next() {
		var (
			b            int64
			p            HostPoint
			memUsed      float64
			memTotal     int64
			gpu, gpuUsed sql.NullFloat64
			gpuTotal     sql.NullInt64
		)
		if err := rows.Scan(&b, &p.CPUPercent, &memUsed, &memTotal, &p.Load1, &gpu, &gpuUsed, &gpuTotal); err != nil {
			return nil, fmt.Errorf("scan host metrics: %w", err)
		}
		p.Time = time.Unix(b, 0).UTC()
		p.MemoryUsedBytes, p.MemoryTotalBytes = uint64(memUsed), uint64(memTotal)
		if gpu.Valid {
			v := gpu.Float64
			p.GPUPercent = &v
		}
		if gpuUsed.Valid {
			v := uint64(gpuUsed.Float64)
			p.GPUMemoryUsedBytes = &v
		}
		if gpuTotal.Valid {
			v := uint64(gpuTotal.Int64)
			p.GPUMemoryTotalBytes = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Container returns one container's samples like Host.
func (s *Store) Container(ctx context.Context, name string, r Range, now time.Time) ([]ContainerPoint, error) {
	step := int64(r.Step / time.Second)
	rows, err := s.db.QueryContext(ctx, `
		SELECT (time / ?) * ? AS b, AVG(cpu_cores), AVG(memory_bytes)
		FROM metrics_container WHERE name = ? AND time > ? AND time <= ? GROUP BY b ORDER BY b`,
		step, step, name, now.Add(-r.Span).Unix(), now.Unix())
	if err != nil {
		return nil, fmt.Errorf("query container metrics: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []ContainerPoint{}
	for rows.Next() {
		var (
			b   int64
			p   ContainerPoint
			mem float64
		)
		if err := rows.Scan(&b, &p.CPUCores, &mem); err != nil {
			return nil, fmt.Errorf("scan container metrics: %w", err)
		}
		p.Time = time.Unix(b, 0).UTC()
		p.MemoryBytes = uint64(mem)
		out = append(out, p)
	}
	return out, rows.Err()
}

func nullFloat(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullUint(v *uint64) any {
	if v == nil {
		return nil
	}
	return int64(*v)
}
