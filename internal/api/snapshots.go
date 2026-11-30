package api

import (
	"context"
	"net/http"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/containers"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

// StorageReader reports pool usage (GET /storage).
type StorageReader interface {
	Usage(ctx context.Context) ([]storage.PoolUsage, error)
}

type updateRequest struct {
	Limits      *limitsBody `json:"limits"`
	Autostart   *bool       `json:"autostart"`
	Description *string     `json:"description"`
}

// handleContainerUpdate serves PATCH /api/v1/containers/{name} → 202 job.
// Omitted fields stay as they are; limits are replaced as a whole.
func (s *Server) handleContainerUpdate(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var req updateRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	u := containers.UpdateRequest{Autostart: req.Autostart, Description: req.Description}
	if req.Limits != nil {
		l := arilxc.Limits(*req.Limits)
		u.Limits = &l
	}
	s.accepted(w, r)(s.containers.Update(r.Context(), name, u))
}

type snapshotBody struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UsedBytes uint64    `json:"used_bytes"`
	Volumes   []string  `json:"volumes"`
}

type snapshotListResponse struct {
	Snapshots []snapshotBody `json:"snapshots"`
}

// handleSnapshotList serves GET /api/v1/containers/{name}/snapshots,
// oldest first.
func (s *Server) handleSnapshotList(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	snaps, err := s.containers.Snapshots(r.Context(), name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]snapshotBody, len(snaps))
	for i, sn := range snaps {
		out[i] = snapshotBody{Name: sn.Name, CreatedAt: sn.CreatedAt.UTC(), UsedBytes: sn.UsedBytes, Volumes: nonNil(sn.Volumes)}
	}
	s.writeJSON(w, http.StatusOK, snapshotListResponse{Snapshots: out})
}

type snapshotCreateRequest struct {
	Name           string `json:"name"`
	IncludeVolumes bool   `json:"include_volumes"`
}

// handleSnapshotCreate serves POST /api/v1/containers/{name}/snapshots.
func (s *Server) handleSnapshotCreate(w http.ResponseWriter, r *http.Request) {
	name, err := pathName(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var req snapshotCreateRequest
	if err := decodeJSON(w, r, &req, false); err != nil {
		s.writeError(w, r, err)
		return
	}
	snap, err := core.ParseSnapshotName(req.Name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	setAuditTarget(r, name.String()+"@"+snap.String())
	s.accepted(w, r)(s.containers.CreateSnapshot(r.Context(), name, snap, req.IncludeVolumes))
}

// pathSnapshot validates the {name} and {snap} path values and sets the
// audit target to name@snap.
func pathSnapshot(r *http.Request) (core.ContainerName, core.SnapshotName, error) {
	name, err := pathName(r)
	if err != nil {
		return core.ContainerName{}, core.SnapshotName{}, err
	}
	snap, err := core.ParseSnapshotName(r.PathValue("snap"))
	if err != nil {
		return core.ContainerName{}, core.SnapshotName{}, err
	}
	setAuditTarget(r, name.String()+"@"+snap.String())
	return name, snap, nil
}

type restoreRequest struct {
	DiscardNewer bool `json:"discard_newer"`
}

// handleSnapshotRestore serves POST …/snapshots/{snap}/restore. Without
// discard_newer, restoring a snapshot that has newer ones is
// 409 snapshot_not_latest (ZFS would destroy them).
func (s *Server) handleSnapshotRestore(w http.ResponseWriter, r *http.Request) {
	name, snap, err := pathSnapshot(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	var req restoreRequest
	if err := decodeJSON(w, r, &req, true); err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.containers.RestoreSnapshot(r.Context(), name, snap, req.DiscardNewer))
}

// handleSnapshotDelete serves DELETE …/snapshots/{snap}.
func (s *Server) handleSnapshotDelete(w http.ResponseWriter, r *http.Request) {
	name, snap, err := pathSnapshot(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.accepted(w, r)(s.containers.DeleteSnapshot(r.Context(), name, snap))
}

type storageResponse struct {
	Pools []storage.PoolUsage `json:"pools"`
}

// handleStorage serves GET /api/v1/storage: every pool with its usage.
func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) {
	pools, err := s.storage.Usage(r.Context())
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, storageResponse{Pools: pools})
}
