package api

import (
	"fmt"
	"math"
	"net/http"
	"time"
)

type healthResponse struct {
	Status string `json:"status"`
}

// handleHealth serves GET /api/v1/health: liveness only, no host access.
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, healthResponse{Status: "ok"})
}

type hostResponse struct {
	Hostname         string `json:"hostname"`
	OS               string `json:"os"`
	Kernel           string `json:"kernel"`
	UptimeS          int64  `json:"uptime_s"`
	CPUCores         int    `json:"cpu_cores"`
	MemoryTotalBytes uint64 `json:"memory_total_bytes"`
	PlatformVersion  string `json:"platform_version"`
}

// handleHost serves GET /api/v1/host (SPEC §7.2).
func (s *Server) handleHost(w http.ResponseWriter, r *http.Request) {
	info, err := s.host.Read(r.Context())
	if err != nil {
		s.writeError(w, r, fmt.Errorf("read host info: %w", err))
		return
	}
	s.writeJSON(w, http.StatusOK, hostResponse{
		Hostname:         info.Hostname,
		OS:               info.OS,
		Kernel:           info.Kernel,
		UptimeS:          info.UptimeSeconds,
		CPUCores:         info.CPUCores,
		MemoryTotalBytes: info.MemoryTotalBytes,
		PlatformVersion:  s.version,
	})
}

type capabilitiesResponse struct {
	ZFS      bool `json:"zfs"`
	NVIDIA   bool `json:"nvidia"`
	KVM      bool `json:"kvm"`
	CgroupV2 bool `json:"cgroup_v2"`
}

// handleCapabilities serves GET /api/v1/host/capabilities (SPEC §7.2).
func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	c, err := s.host.Capabilities(r.Context())
	if err != nil {
		s.writeError(w, r, fmt.Errorf("read capabilities: %w", err))
		return
	}
	s.writeJSON(w, http.StatusOK, capabilitiesResponse{ZFS: c.ZFS, NVIDIA: c.NVIDIA, KVM: c.KVM, CgroupV2: c.CgroupV2})
}

type statsResponse struct {
	CPUPercent           float64    `json:"cpu_percent"`
	MemoryTotalBytes     uint64     `json:"memory_total_bytes"`
	MemoryAvailableBytes uint64     `json:"memory_available_bytes"`
	Load                 [3]float64 `json:"load"`
}

// statsSample is how long GET /host/stats samples CPU usage.
const statsSample = 250 * time.Millisecond

// handleStats serves GET /api/v1/host/stats (SPEC §7.2).
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	st, err := s.host.Stats(r.Context(), statsSample)
	if err != nil {
		s.writeError(w, r, fmt.Errorf("read host stats: %w", err))
		return
	}
	s.writeJSON(w, http.StatusOK, statsResponse{
		CPUPercent: math.Round(st.CPUPercent*10) / 10, MemoryTotalBytes: st.MemoryTotalBytes,
		MemoryAvailableBytes: st.MemoryAvailableBytes, Load: st.Load,
	})
}

type gpuBody struct {
	Index              int    `json:"index"`
	Name               string `json:"name"`
	UUID               string `json:"uuid"`
	MemoryTotalBytes   uint64 `json:"memory_total_bytes"`
	MemoryUsedBytes    uint64 `json:"memory_used_bytes"`
	UtilizationPercent int    `json:"utilization_percent"`
	DriverVersion      string `json:"driver_version"`
}

type gpusResponse struct {
	GPUs []gpuBody `json:"gpus"`
}

// handleGPUs serves GET /api/v1/host/gpus (SPEC §7.2): an empty list when
// the host has no NVIDIA GPU.
func (s *Server) handleGPUs(w http.ResponseWriter, r *http.Request) {
	resp := gpusResponse{GPUs: []gpuBody{}}
	if s.gpus != nil {
		gpus, err := s.gpus.GPUs(r.Context())
		if err != nil {
			s.writeError(w, r, fmt.Errorf("list GPUs: %w", err))
			return
		}
		for _, g := range gpus {
			resp.GPUs = append(resp.GPUs, gpuBody(g))
		}
	}
	s.writeJSON(w, http.StatusOK, resp)
}
