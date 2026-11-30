package api

import (
	"fmt"
	"net/http"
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
