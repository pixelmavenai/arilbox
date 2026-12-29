package api

import (
	"context"
	"net/http"
	"time"

	"github.com/pixelmavenai/arilbox/internal/metrics"
)

// MetricsReader reads the recorded metrics history.
type MetricsReader interface {
	Host(ctx context.Context, r metrics.Range, now time.Time) ([]metrics.HostPoint, error)
	Container(ctx context.Context, name string, r metrics.Range, now time.Time) ([]metrics.ContainerPoint, error)
}

type hostMetricsResponse struct {
	Range       string              `json:"range"`
	StepSeconds int                 `json:"step_seconds"`
	Points      []metrics.HostPoint `json:"points"`
}

type containerMetricsResponse struct {
	Range       string                   `json:"range"`
	StepSeconds int                      `json:"step_seconds"`
	Points      []metrics.ContainerPoint `json:"points"`
}

// handleHostMetrics serves GET /host/metrics?range=1h|6h|24h.
func (s *Server) handleHostMetrics(w http.ResponseWriter, r *http.Request) {
	rg, err := metrics.ParseRange(r.URL.Query().Get("range"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	pts, err := s.metrics.Host(r.Context(), rg, time.Now())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, hostMetricsResponse{Range: rg.Name, StepSeconds: int(rg.Step / time.Second), Points: pts})
}

// handleContainerMetrics serves GET /containers/{name}/metrics?range=….
func (s *Server) handleContainerMetrics(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	rg, err := metrics.ParseRange(r.URL.Query().Get("range"))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if _, err := s.containers.Get(r.Context(), name); err != nil {
		s.writeError(w, r, err) // 404 for unmanaged or unknown containers
		return
	}
	pts, err := s.metrics.Container(r.Context(), name.String(), rg, time.Now())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, containerMetricsResponse{Range: rg.Name, StepSeconds: int(rg.Step / time.Second), Points: pts})
}
