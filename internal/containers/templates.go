package containers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
	"github.com/pixelmavenai/arilbox/internal/db"
	"github.com/pixelmavenai/arilbox/internal/jobs"
)

// Templates (SPEC §5.5) are root filesystems the daemon prepares once and
// containers are cloned from: a builder container is created from a
// downloaded image on the template's own dataset, provisioned with commands
// run inside it, stopped, and the dataset is sealed with a snapshot. The
// builder is then removed; the template stays. A changed template gets a new
// name (the version is part of it), so existing clones keep their origin.

// BuilderPrefix starts the names of template builder containers. Users
// cannot create containers with this prefix.
const BuilderPrefix = "arilbox-build-"

// KindTemplateBuild is the job kind of BuildTemplate.
const KindTemplateBuild = "template.build"

// sealSnapshot is the snapshot name of a sealed template.
const sealSnapshot = "sealed"

const (
	templateBuilding = "building"
	templateReady    = "ready"
)

// TemplateSpec describes a template the daemon builds.
type TemplateSpec struct {
	Name    core.ContainerName // dataset name below <pool>/templates, version included
	From    arilxc.Template    // the downloaded image it starts from
	Builder core.ContainerName // the temporary builder container
	Pool    string             // "" means the default pool
	Steps   []ProvisionStep
}

// ProvisionStep is one command run (without a shell) inside the builder.
type ProvisionStep struct {
	Label   string
	Cmd     []string
	Stdin   []byte        // nil means none
	Timeout time.Duration // zero means 10 minutes
}

// templateRecord is a row of the templates table.
type templateRecord struct {
	Name, Pool, Version, State, Builder string
	Distro                              arilxc.DistroConfig
}

func (s *Store) getTemplate(ctx context.Context, name string) (templateRecord, bool, error) {
	var r templateRecord
	var distro string
	err := s.db.QueryRowContext(ctx, `SELECT name, pool, version, state, builder, distro FROM templates WHERE name = ?`, name).
		Scan(&r.Name, &r.Pool, &r.Version, &r.State, &r.Builder, &distro)
	if errors.Is(err, sql.ErrNoRows) {
		return templateRecord{}, false, nil
	}
	if err != nil {
		return templateRecord{}, false, fmt.Errorf("get template %s: %w", name, err)
	}
	if err := json.Unmarshal([]byte(distro), &r.Distro); err != nil {
		return templateRecord{}, false, fmt.Errorf("decode template %s: %w", name, err)
	}
	return r, true, nil
}

func (s *Store) putTemplate(ctx context.Context, r templateRecord, now time.Time) error {
	distro, err := json.Marshal(r.Distro)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO templates (name, pool, version, state, builder, distro, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET pool = excluded.pool, version = excluded.version, state = excluded.state,
			builder = excluded.builder, distro = excluded.distro, updated_at = excluded.updated_at`,
		r.Name, r.Pool, r.Version, r.State, r.Builder, string(distro), db.FormatTime(now))
	if err != nil {
		return fmt.Errorf("save template %s: %w", r.Name, err)
	}
	return nil
}

func (s *Store) deleteTemplate(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM templates WHERE name = ?`, name); err != nil {
		return fmt.Errorf("delete template %s: %w", name, err)
	}
	return nil
}

func (s *Service) templatePool(spec TemplateSpec) string {
	if spec.Pool != "" {
		return spec.Pool
	}
	return s.o.DefaultStorage
}

// TemplateReady returns the template as a Base if it is built and sealed.
func (s *Service) TemplateReady(ctx context.Context, spec TemplateSpec) (Base, bool, error) {
	pool := s.templatePool(spec)
	r, found, err := s.o.Store.getTemplate(ctx, spec.Name.String())
	if err != nil || !found || r.State != templateReady || r.Pool != pool {
		return Base{}, false, err
	}
	version, err := core.ParseSnapshotName(r.Version)
	if err != nil {
		return Base{}, false, err
	}
	ok, err := s.o.Storage.TemplateExists(ctx, pool, spec.Name, version)
	if err != nil || !ok {
		return Base{}, false, err
	}
	return Base{Template: spec.Name, Version: version, Distro: r.Distro}, true, nil
}

// BuildTemplate submits a job that builds the template unless it is ready.
func (s *Service) BuildTemplate(ctx context.Context, spec TemplateSpec) (string, error) {
	if err := s.checkTemplateSpec(spec); err != nil {
		return "", err
	}
	return s.o.Jobs.Submit(ctx, jobs.Spec{
		Kind: KindTemplateBuild, Target: "template/" + spec.Name.String(),
		Steps: []jobs.Step{s.EnsureTemplateStep(spec, nil)},
	})
}

func (s *Service) checkTemplateSpec(spec TemplateSpec) error {
	if spec.Name.IsZero() || spec.Builder.IsZero() {
		return invalid("template and builder names are required")
	}
	if _, err := arilxc.ParseTemplate(spec.From.Distro, spec.From.Release); err != nil {
		return err
	}
	return s.o.Storage.CanHostContainers(s.templatePool(spec))
}

// EnsureTemplateStep returns a job step that builds the template if it is
// not ready yet and stores the result in *out (if out is not nil). Builds
// are serialized across jobs. The step has no compensation: a finished
// template is shared, and a failed build cleans up after itself.
func (s *Service) EnsureTemplateStep(spec TemplateSpec, out *Base) jobs.Step {
	return jobs.StepFunc{
		StepID: "ensure_template", StepLabel: "Preparing the app runtime template",
		RunFn: func(ctx context.Context, jc *jobs.Ctx) error {
			if err := s.checkTemplateSpec(spec); err != nil {
				return err
			}
			select {
			case s.tplLock <- struct{}{}:
				defer func() { <-s.tplLock }()
			case <-ctx.Done():
				return ctx.Err()
			}
			base, ok, err := s.TemplateReady(ctx, spec)
			if err != nil {
				return err
			}
			if ok {
				jc.Logf("Template %s is ready", spec.Name)
			} else if base, err = s.buildTemplate(ctx, jc, spec); err != nil {
				return coded{"template_build_failed", "Building the template " + spec.Name.String() + " failed", err}
			}
			if out != nil {
				*out = base
			}
			return nil
		},
	}
}

// buildTemplate builds and seals the template. The caller holds tplLock.
func (s *Service) buildTemplate(ctx context.Context, jc *jobs.Ctx, spec TemplateSpec) (_ Base, err error) {
	pool := s.templatePool(spec)
	name, builder := spec.Name, spec.Builder

	// A build interrupted earlier (daemon restart) left its builder: the
	// record says it is ours, so remove it. Anything else named like the
	// builder is not ours and stops the build.
	if r, found, err := s.o.Store.getTemplate(ctx, name.String()); err != nil {
		return Base{}, err
	} else if found {
		if r.State == templateBuilding {
			if b, perr := core.ParseContainerName(r.Builder); perr == nil {
				jc.Logf("Removing the builder %s left by an interrupted build", b)
				if err := s.removeBuilder(ctx, jc, b, r.Pool, name); err != nil {
					return Base{}, err
				}
			}
		}
		if err := s.o.Storage.DestroyTemplate(ctx, r.Pool, name); err != nil {
			return Base{}, err
		}
		if err := s.o.Store.deleteTemplate(ctx, name.String()); err != nil {
			return Base{}, err
		}
	}
	if _, err := s.o.Backend.Info(ctx, builder); err == nil {
		return Base{}, fmt.Errorf("%w: a container named %s exists; remove it to build the template", arilxc.ErrExists, builder)
	} else if !errors.Is(err, arilxc.ErrNotFound) {
		return Base{}, err
	}
	// A dataset below <pool>/templates without a record is a leftover of
	// ours (that namespace belongs to the daemon).
	if err := s.o.Storage.DestroyTemplate(ctx, pool, name); err != nil {
		return Base{}, err
	}

	rec := templateRecord{Name: name.String(), Pool: pool, Version: sealSnapshot, State: templateBuilding, Builder: builder.String()}
	if err := s.o.Store.putTemplate(ctx, rec, s.o.Now()); err != nil {
		return Base{}, err
	}
	defer func() {
		if err == nil {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		jc.Logf("Build failed; removing the builder and the unfinished template")
		cerr := errors.Join(
			s.removeBuilder(cctx, jc, builder, pool, name),
			s.o.Storage.DestroyTemplate(cctx, pool, name),
		)
		if cerr == nil {
			cerr = s.o.Store.deleteTemplate(cctx, name.String())
		}
		if cerr != nil {
			jc.Logf("Cleanup after the failed build was incomplete: %v", cerr)
		}
	}()

	jc.Logf("Creating the builder container %s from %s", builder, spec.From)
	if err := s.o.Storage.CreateTemplateFS(ctx, pool, name, s.o.RootfsPath(builder)); err != nil {
		return Base{}, err
	}
	if err := s.o.Backend.Create(ctx, arilxc.CreateSpec{
		Name: builder, Template: spec.From, Storage: pool,
		Network: arilxc.Network{Bridge: s.o.Bridge, Mode: "dhcp"}, Nesting: true,
	}); err != nil {
		s.logTail(jc, builder)
		return Base{}, err
	}
	if err := s.o.Backend.Start(ctx, builder); err != nil {
		s.logTail(jc, builder)
		return Base{}, err
	}
	for i, st := range spec.Steps {
		jc.Logf("[%d/%d] %s", i+1, len(spec.Steps), st.Label)
		if err := s.execStep(ctx, jc, builder, st); err != nil {
			return Base{}, err
		}
	}
	if err := s.o.Backend.Stop(ctx, builder, time.Minute); err != nil {
		return Base{}, err
	}
	distro, err := s.o.Backend.DistroConfig(ctx, builder)
	if err != nil {
		return Base{}, err
	}
	version, err := core.ParseSnapshotName(sealSnapshot)
	if err != nil {
		return Base{}, err
	}
	if err := s.o.Storage.SealTemplate(ctx, pool, name, version); err != nil {
		return Base{}, err
	}
	if err := s.destroyBuilderDefinition(ctx, jc, builder); err != nil {
		return Base{}, err
	}
	rec.State, rec.Distro = templateReady, distro
	if err := s.o.Store.putTemplate(ctx, rec, s.o.Now()); err != nil {
		return Base{}, err
	}
	jc.Logf("Template %s is ready", name)
	return Base{Template: name, Version: version, Distro: distro}, nil
}

// removeBuilder stops the builder and removes it with the template dataset
// (mounted as its rootfs). Missing pieces are fine.
func (s *Service) removeBuilder(ctx context.Context, jc *jobs.Ctx, builder core.ContainerName, pool string, tpl core.ContainerName) error {
	if err := s.o.Backend.Kill(ctx, builder); err != nil && !errors.Is(err, arilxc.ErrNotFound) {
		return err
	}
	if err := s.o.Storage.DestroyTemplate(ctx, pool, tpl); err != nil {
		return err
	}
	return s.destroyBuilderDefinition(ctx, jc, builder)
}

// destroyBuilderDefinition removes the builder's LXC definition once its
// rootfs is no longer mounted there.
func (s *Service) destroyBuilderDefinition(ctx context.Context, jc *jobs.Ctx, builder core.ContainerName) error {
	if _, err := s.o.Backend.Info(ctx, builder); errors.Is(err, arilxc.ErrNotFound) {
		return nil
	}
	if s.o.PrepareRootfs != nil {
		if err := s.o.PrepareRootfs(builder); err != nil {
			return err
		}
	}
	if err := s.o.Backend.Destroy(ctx, builder); err != nil && !errors.Is(err, arilxc.ErrNotFound) {
		s.logTail(jc, builder)
		return err
	}
	return nil
}

// ExecError is a command inside a container that exited non-zero.
type ExecError struct {
	Cmd      string
	ExitCode int
}

func (e *ExecError) Error() string {
	return fmt.Sprintf("%s exited with status %d", e.Cmd, e.ExitCode)
}

// execStep runs one command inside a container, bounded by coreutils
// timeout (an attached process cannot be cancelled from outside), and logs
// the end of its output if it fails.
func (s *Service) execStep(ctx context.Context, jc *jobs.Ctx, name core.ContainerName, st ProvisionStep) error {
	out, err := s.ExecWithTimeout(ctx, name, st.Cmd, st.Stdin, st.Timeout)
	if err != nil {
		return err
	}
	if out.ExitCode != 0 {
		logOutputTail(jc, out)
		return &ExecError{Cmd: st.Cmd[0], ExitCode: out.ExitCode}
	}
	return nil
}

// ExecWithTimeout runs cmd inside a running container under coreutils
// timeout (default 10 minutes), so it ends even if it hangs. Exit code 124
// means it timed out.
func (s *Service) ExecWithTimeout(ctx context.Context, name core.ContainerName, cmd []string, stdin []byte, d time.Duration) (arilxc.ExecOutput, error) {
	if len(cmd) == 0 {
		return arilxc.ExecOutput{}, errors.New("exec: empty command")
	}
	if d <= 0 {
		d = 10 * time.Minute
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d {
		d = max(time.Until(dl), time.Second)
	}
	if err := ctx.Err(); err != nil {
		return arilxc.ExecOutput{}, err
	}
	full := append([]string{"timeout", "--kill-after=10", strconv.Itoa(int(d.Seconds())) + "s"}, cmd...)
	return s.o.Backend.Exec(ctx, name, full, stdin)
}

// logOutputTail writes the last lines of a failed command's output to the
// job log.
func logOutputTail(jc *jobs.Ctx, out arilxc.ExecOutput) {
	const keep = 20
	for _, stream := range [][]byte{out.Stdout, out.Stderr} {
		lines := strings.Split(strings.TrimRight(string(stream), "\n"), "\n")
		if len(lines) > keep {
			lines = lines[len(lines)-keep:]
		}
		for _, l := range lines {
			if l != "" {
				jc.Logf("  %s", l)
			}
		}
	}
}
