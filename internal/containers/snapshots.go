package containers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/jobs"
	"github.com/pixelmavenai/arilbox/internal/storage"
)

// Snapshots lists a managed container's snapshots, oldest first.
func (s *Service) Snapshots(ctx context.Context, name core.ContainerName) ([]storage.Snapshot, error) {
	r, err := s.record(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.o.Storage.Snapshots(ctx, r.Storage, name)
}

// record returns the record of a managed container or arilxc.ErrNotFound.
func (s *Service) record(ctx context.Context, name core.ContainerName) (Record, error) {
	r, err := s.o.Store.Get(ctx, name.String())
	if errors.Is(err, errNoRecord) {
		return Record{}, fmt.Errorf("%w: %s", arilxc.ErrNotFound, name)
	}
	return r, err
}

// findSnapshot returns ErrSnapshotNotFound unless snap exists.
func (s *Service) findSnapshot(ctx context.Context, pool string, name core.ContainerName, snap core.SnapshotName) error {
	all, err := s.o.Storage.Snapshots(ctx, pool, name)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(x storage.Snapshot) bool { return x.Name == snap.String() }) {
		return fmt.Errorf("%w: %s", storage.ErrSnapshotNotFound, snap)
	}
	return nil
}

// CreateSnapshot submits a snapshot job. Running containers are
// snapshotted as they are: a crash-consistent copy, like pulling the power.
// With includeVolumes all volumes are captured at the same instant.
func (s *Service) CreateSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName, includeVolumes bool) (string, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	if snap.String() == "" {
		return "", invalid("snapshot name is required")
	}
	if err := s.findSnapshot(ctx, c.Storage, name, snap); err == nil {
		return "", fmt.Errorf("%w: %s", storage.ErrSnapshotExists, snap)
	} else if !errors.Is(err, storage.ErrSnapshotNotFound) {
		return "", err
	}
	pool := c.Storage
	step := jobs.StepFunc{
		StepID: "snapshot", StepLabel: "Taking snapshot",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			if includeVolumes {
				jc.Logf("Snapshot %s of the root filesystem and all volumes", snap)
			} else {
				jc.Logf("Snapshot %s of the root filesystem", snap)
			}
			return s.o.Storage.CreateSnapshot(ctx, pool, name, snap, includeVolumes)
		},
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindSnapshot, Target: name.String(), Steps: []jobs.Step{step}})
}

// DeleteSnapshot submits a job that deletes a snapshot (rootfs and volumes).
func (s *Service) DeleteSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName) (string, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	if err := s.findSnapshot(ctx, c.Storage, name, snap); err != nil {
		return "", err
	}
	pool := c.Storage
	step := jobs.StepFunc{
		StepID: "delete_snapshot", StepLabel: "Deleting snapshot",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			return s.o.Storage.DeleteSnapshot(ctx, pool, name, snap)
		},
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindSnapshotDelete, Target: name.String(), Steps: []jobs.Step{step}})
}

// RestoreSnapshot submits a job that returns the container to snap. If newer
// snapshots exist it fails with *storage.NotLatestError (before any job)
// unless discardNewer is set; they are then destroyed by the rollback.
//
// Steps: [stop] → rollback → [start]. A running container is stopped first
// and started again afterwards. If the rollback fails, the container is
// started again (its data is unchanged); a rollback cannot be undone.
func (s *Service) RestoreSnapshot(ctx context.Context, name core.ContainerName, snap core.SnapshotName, discardNewer bool) (string, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	newer, err := s.o.Storage.NewerSnapshots(ctx, c.Storage, name, snap)
	if err != nil {
		return "", err
	}
	if len(newer) > 0 && !discardNewer {
		return "", &storage.NotLatestError{Snapshot: snap.String(), Newer: newer}
	}
	if c.State != arilxc.StateStopped && c.State != arilxc.StateRunning {
		return "", fmt.Errorf("%w: %s is %s", arilxc.ErrWrongState, name, c.State)
	}
	pool := c.Storage
	wasRunning := c.State == arilxc.StateRunning
	var steps []jobs.Step
	if wasRunning {
		steps = append(steps, jobs.StepFunc{
			StepID: "stop", StepLabel: "Stopping container",
			RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
				return s.o.Backend.Stop(ctx, name, 30*time.Second)
			},
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
				jc.Logf("Starting the container again")
				err := s.o.Backend.Start(ctx, name)
				if errors.Is(err, arilxc.ErrNoNetwork) {
					return nil
				}
				return err
			},
		})
	}
	steps = append(steps, jobs.StepFunc{
		StepID: "rollback", StepLabel: "Restoring snapshot",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			if len(newer) > 0 {
				jc.Logf("Discarding newer snapshots: %v", newer)
			}
			return s.o.Storage.Rollback(ctx, pool, name, snap, discardNewer)
		},
	})
	if wasRunning {
		steps = append(steps, s.startStep(name))
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindRestore, Target: name.String(), Steps: steps})
}

// UpdateRequest changes settings of a container; nil fields stay as they are.
type UpdateRequest struct {
	Limits      *arilxc.Limits
	Autostart   *bool
	Description *string
}

// Update submits a job that applies req: disk quota, cgroup limits (live on
// a running container), autostart, then the record. Each applied change is
// reverted if a later step fails.
func (s *Service) Update(ctx context.Context, name core.ContainerName, req UpdateRequest) (string, error) {
	c, err := s.managed(ctx, name)
	if err != nil {
		return "", err
	}
	if req.Limits == nil && req.Autostart == nil && req.Description == nil {
		return "", invalid("nothing to change")
	}
	if req.Limits != nil {
		if err := arilxc.ValidateLimits(*req.Limits); err != nil {
			return "", err
		}
	}
	if req.Description != nil && len(*req.Description) > 1024 {
		return "", invalid("description is longer than 1024 characters")
	}
	pool, old := c.Storage, c.Limits
	next := Record{Name: c.Name, Limits: c.Limits, Autostart: c.Autostart, Description: c.Description}
	var steps []jobs.Step
	if l := req.Limits; l != nil {
		next.Limits = *l
		if l.DiskGB != old.DiskGB {
			steps = append(steps, jobs.StepFunc{
				StepID: "quota", StepLabel: "Changing disk quota",
				RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
					return s.o.Storage.SetQuota(ctx, pool, name, l.DiskGB)
				},
				CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
					return s.o.Storage.SetQuota(ctx, pool, name, old.DiskGB)
				},
			})
		}
		cg, oldCg := *l, old
		cg.DiskGB, oldCg.DiskGB = 0, 0
		if cg != oldCg {
			steps = append(steps, jobs.StepFunc{
				StepID: "limits", StepLabel: "Changing limits",
				RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
					return s.o.Backend.SetLimits(ctx, name, *l)
				},
				CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error {
					return s.o.Backend.SetLimits(ctx, name, old)
				},
			})
		}
	}
	if a := req.Autostart; a != nil && *a != c.Autostart {
		next.Autostart = *a
		was := c.Autostart
		steps = append(steps, jobs.StepFunc{
			StepID: "autostart", StepLabel: "Changing autostart",
			RunFn:        func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Backend.SetAutostart(ctx, name, *a) },
			CompensateFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Backend.SetAutostart(ctx, name, was) },
		})
	}
	if d := req.Description; d != nil {
		next.Description = *d
	}
	steps = append(steps, jobs.StepFunc{
		StepID: "save", StepLabel: "Saving settings",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error { return s.o.Store.Update(ctx, next) },
	})
	return s.o.Jobs.Submit(ctx, jobs.Spec{Kind: KindUpdate, Target: name.String(), Steps: steps})
}
