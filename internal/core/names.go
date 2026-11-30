// Package core holds types, validators, errors and configuration shared by all
// Arilbox packages.
package core

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	containerNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	snapshotNameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
)

// reservedContainerNames cannot be used as container names (SPEC §5.2).
func isReservedContainerName(s string) bool {
	switch s {
	case "arilbox", "host", "default":
		return true
	}
	return false
}

// ContainerName is a validated container name. The zero value is invalid; obtain
// one with ParseContainerName.
type ContainerName struct{ s string }

// ParseContainerName validates s against the container name rules in SPEC §5.2:
// regex ^[a-z][a-z0-9-]{0,62}$, no trailing '-', not a reserved name.
func ParseContainerName(s string) (ContainerName, error) {
	if !containerNameRe.MatchString(s) || strings.HasSuffix(s, "-") {
		return ContainerName{}, fmt.Errorf("%w: container name %q", ErrInvalidName, s)
	}
	if isReservedContainerName(s) {
		return ContainerName{}, fmt.Errorf("%w: container name %q is reserved", ErrInvalidName, s)
	}
	return ContainerName{s: s}, nil
}

// String returns the name as a plain string.
func (n ContainerName) String() string { return n.s }

// IsZero reports whether n is the zero (invalid) value.
func (n ContainerName) IsZero() bool { return n.s == "" }

// SnapshotName is a validated snapshot name. The zero value is invalid; obtain
// one with ParseSnapshotName.
type SnapshotName struct{ s string }

// ParseSnapshotName validates s against ^[a-z0-9][a-z0-9._-]{0,62}$ (SPEC §5.2).
func ParseSnapshotName(s string) (SnapshotName, error) {
	if !snapshotNameRe.MatchString(s) {
		return SnapshotName{}, fmt.Errorf("%w: snapshot name %q", ErrInvalidName, s)
	}
	return SnapshotName{s: s}, nil
}

// String returns the name as a plain string.
func (n SnapshotName) String() string { return n.s }

// IsZero reports whether n is the zero (invalid) value.
func (n SnapshotName) IsZero() bool { return n.s == "" }
