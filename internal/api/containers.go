package api

import (
	"net/http"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
)

type limitsBody struct {
	Cores    int `json:"cores"`
	MemoryMB int `json:"memory_mb"`
	SwapMB   int `json:"swap_mb"`
	DiskGB   int `json:"disk_gb"`
	PidsMax  int `json:"pids_max"`
}

type containerResponse struct {
	Name        string       `json:"name"`
	State       arilxc.State `json:"state"`
	IPv4        []string     `json:"ipv4"`
	IPv6        []string     `json:"ipv6"`
	PID         int          `json:"pid"`
	CPUUsageNs  uint64       `json:"cpu_usage_ns"`
	MemoryBytes uint64       `json:"memory_bytes"`
	CreatedAt   time.Time    `json:"created_at"`
	Template    string       `json:"template"`
	GPU         bool         `json:"gpu"`
	GPUs        []int        `json:"gpus"`
	AppID       string       `json:"app_id,omitempty"`
	Storage     string       `json:"storage"`
	Limits      limitsBody   `json:"limits"`
	Bridge      string       `json:"bridge"`
	Nesting     bool         `json:"nesting"`
	Autostart   bool         `json:"autostart"`
	Description string       `json:"description"`
	Volumes     []volumeBody `json:"volumes"`
	// DiskUsedBytes is the rootfs usage; only in GET /containers/{name}.
	DiskUsedBytes *uint64 `json:"disk_used_bytes,omitempty"`
}

type volumeBody struct {
	Name      string `json:"name"`
	SizeGB    int    `json:"size_gb"`
	Mount     string `json:"mount"`
	UsedBytes uint64 `json:"used_bytes"`
}

func toContainerResponse(c containers.Container) containerResponse {
	return containerResponse{
		Name:        c.Name,
		State:       c.State,
		IPv4:        nonNil(c.IPv4),
		IPv6:        nonNil(c.IPv6),
		PID:         c.PID,
		CPUUsageNs:  c.CPUUsageNs,
		MemoryBytes: c.MemoryBytes,
		CreatedAt:   c.CreatedAt.UTC(),
		Template:    c.Template,
		GPU:         c.GPU,
		GPUs:        nonNilInts(c.GPUs),
		AppID:       c.AppID,
		Storage:     c.Storage,
		Limits:      limitsBody(c.Limits),
		Bridge:      c.Bridge,
		Nesting:     c.Nesting,
		Autostart:   c.Autostart,
		Description: c.Description,
		Volumes:     toVolumes(c.Volumes),
	}
}

func toVolumes(vs []containers.VolumeInfo) []volumeBody {
	out := make([]volumeBody, len(vs))
	for i, v := range vs {
		out[i] = volumeBody{Name: v.Name, SizeGB: v.SizeGB, Mount: v.Path, UsedBytes: v.UsedBytes}
	}
	return out
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

type containerListResponse struct {
	Containers []containerResponse `json:"containers"`
}

type jobAcceptedResponse struct {
	JobID string `json:"job_id"`
}

// pathName validates the {name} path value.
func pathName(r *http.Request) (core.ContainerName, error) {
	return core.ParseContainerName(r.PathValue("name"))
}

// handleContainerList serves GET /api/v1/containers.
func (s *Server) handleContainerList(w http.ResponseWriter, r *http.Request) {
	list, err := s.containers.List(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := containerListResponse{Containers: make([]containerResponse, 0, len(list))}
	for _, c := range list {
		out.Containers = append(out.Containers, toContainerResponse(c))
	}
	s.writeJSON(w, http.StatusOK, out)
}

// handleContainerGet serves GET /api/v1/containers/{name}.
func (s *Server) handleContainerGet(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	c, err := s.containers.Get(r.Context(), name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	resp := toContainerResponse(c)
	used := c.DiskUsedBytes
	resp.DiskUsedBytes = &used
	s.writeJSON(w, http.StatusOK, resp)
}

type createRequest struct {
	Name     string `json:"name"`
	Template struct {
		Distro  string `json:"distro"`
		Release string `json:"release"`
	} `json:"template"`
	Storage string     `json:"storage"`
	Limits  limitsBody `json:"limits"`
	Network struct {
		Bridge string `json:"bridge"`
		Mode   string `json:"mode"`
	} `json:"network"`
	GPU         bool   `json:"gpu"`
	GPUs        []int  `json:"gpus"`
	Nesting     bool   `json:"nesting"`
	Autostart   bool   `json:"autostart"`
	Description string `json:"description"`
	Volumes     []struct {
		Name   string `json:"name"`
		SizeGB int    `json:"size_gb"`
		Mount  string `json:"mount"`
	} `json:"volumes"`
}

// handleContainerCreate serves POST /api/v1/containers → 202 job.
func (s *Server) handleContainerCreate(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	name, err := core.ParseContainerName(req.Name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	setAuditTarget(r, name.String())
	vols := make([]containers.VolumeRequest, 0, len(req.Volumes))
	for _, v := range req.Volumes {
		vn, err := core.ParseVolumeName(v.Name)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		mount, err := core.ParseMountPath(v.Mount)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		vols = append(vols, containers.VolumeRequest{Name: vn, SizeGB: v.SizeGB, Path: mount})
	}
	id, err := s.containers.Create(r.Context(), containers.CreateRequest{
		Name:        name,
		Distro:      req.Template.Distro,
		Release:     req.Template.Release,
		Storage:     req.Storage,
		Limits:      arilxc.Limits(req.Limits),
		Bridge:      req.Network.Bridge,
		NetworkMode: req.Network.Mode,
		GPU:         req.GPU,
		GPUs:        req.GPUs,
		Nesting:     req.Nesting,
		Autostart:   req.Autostart,
		Volumes:     vols,
		Description: req.Description,
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusAccepted, jobAcceptedResponse{JobID: id})
}

// handleContainerDelete serves DELETE /api/v1/containers/{name}?force=&keep_volumes=.
func (s *Server) handleContainerDelete(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	force, err := queryBool(r, "force")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	keep, err := queryBool(r, "keep_volumes")
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.containers.Delete(r.Context(), name, force, keep))
}

// handleContainerStart serves POST /api/v1/containers/{name}/start.
func (s *Server) handleContainerStart(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.containers.Start(r.Context(), name))
}

type stopRequest struct {
	TimeoutS int `json:"timeout_s"`
}

// handleContainerStop serves POST /api/v1/containers/{name}/stop with an
// optional body {"timeout_s": 30}.
func (s *Server) handleContainerStop(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var req stopRequest
	if err := decodeJSON(w, r, &req, true); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.containers.Stop(r.Context(), name, time.Duration(req.TimeoutS)*time.Second))
}

// handleContainerRestart serves POST /api/v1/containers/{name}/restart.
func (s *Server) handleContainerRestart(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.containers.Restart(r.Context(), name))
}

// accepted writes 202 {"job_id"} or the error.
func (s *Server) accepted(w http.ResponseWriter, r *http.Request) func(string, error) {
	return func(id string, err error) {
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		s.writeJSON(w, http.StatusAccepted, jobAcceptedResponse{JobID: id})
	}
}

func nonNilInts(v []int) []int {
	if v == nil {
		return []int{}
	}
	return v
}
