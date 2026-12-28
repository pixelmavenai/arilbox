package containers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pixelmavenai/arilbox/internal/arilxc"
	"github.com/pixelmavenai/arilbox/internal/core"
)

// AutostartResult says what StartAutostart did.
type AutostartResult struct {
	Started []string // a start job was submitted
	Jobs    []string // the start jobs' IDs, in the order of Started
	Skipped []string // already running, or its pool is unavailable
}

// StartAutostart submits a start job for every stopped container marked
// autostart (SPEC §5.3). The daemon calls it once per host boot, after the
// bridge and storage are ready; LXC's own autostart is off for our
// containers. A container whose pool is unavailable is skipped. The error
// joins every container that could not be submitted; the rest still are.
func (s *Service) StartAutostart(ctx context.Context) (AutostartResult, error) {
	var res AutostartResult
	list, err := s.List(ctx)
	if err != nil {
		return res, err
	}
	var errs []error
	for _, c := range list {
		if !c.Autostart {
			continue
		}
		if c.State != arilxc.StateStopped || s.o.Storage.CanHostContainers(c.Storage) != nil {
			res.Skipped = append(res.Skipped, c.Name)
			continue
		}
		name, err := core.ParseContainerName(c.Name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		id, err := s.Start(ctx, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("autostart %s: %w", c.Name, err))
			continue
		}
		res.Started = append(res.Started, c.Name)
		res.Jobs = append(res.Jobs, id)
	}
	return res, errors.Join(errs...)
}

// FirstStartSinceBoot reports whether this is the daemon's first start since
// the host booted, comparing the kernel's boot ID with the one recorded in
// file, and records the current one. Autostart runs only then, so restarting
// the daemon (or upgrading the package) never starts containers a user
// stopped. If the boot ID cannot be read, it reports true: starting too
// often beats never starting.
func FirstStartSinceBoot(bootIDPath, file string) (bool, error) {
	cur, err := os.ReadFile(bootIDPath)
	if err != nil {
		return true, fmt.Errorf("read boot id: %w", err)
	}
	id := strings.TrimSpace(string(cur))
	prev, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("read %s: %w", filepath.Base(file), err)
	}
	if strings.TrimSpace(string(prev)) == id {
		return false, nil
	}
	if err := os.WriteFile(file, []byte(id+"\n"), 0o600); err != nil {
		return true, fmt.Errorf("record boot id: %w", err)
	}
	return true, nil
}
