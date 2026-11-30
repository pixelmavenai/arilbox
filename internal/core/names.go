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

var usernameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Username is a validated user name. The zero value is invalid; obtain one
// with ParseUsername.
type Username struct{ s string }

// ParseUsername validates s against ^[a-z][a-z0-9_-]{0,31}$ (SPEC §12).
func ParseUsername(s string) (Username, error) {
	if !usernameRe.MatchString(s) {
		return Username{}, fmt.Errorf("%w: username must be 1-32 characters: a-z first, then a-z, 0-9, _ or -", ErrInvalidName)
	}
	return Username{s: s}, nil
}

// String returns the name as a plain string.
func (u Username) String() string { return u.s }

// IsZero reports whether u is the zero (invalid) value.
func (u Username) IsZero() bool { return u.s == "" }

var volumeNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// VolumeName is a validated data volume name. The zero value is invalid;
// obtain one with ParseVolumeName.
type VolumeName struct{ s string }

// ParseVolumeName validates s against ^[a-z][a-z0-9-]{0,31}$ without a
// trailing '-' (SPEC §6.3).
func ParseVolumeName(s string) (VolumeName, error) {
	if !volumeNameRe.MatchString(s) || strings.HasSuffix(s, "-") {
		return VolumeName{}, fmt.Errorf("%w: volume name %q", ErrInvalidName, s)
	}
	return VolumeName{s: s}, nil
}

// String returns the name as a plain string.
func (n VolumeName) String() string { return n.s }

var mountPathRe = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)

// MountPath is a validated absolute path inside a container where a volume
// is mounted. The zero value is invalid; obtain one with ParseMountPath.
type MountPath struct{ s string }

// ParseMountPath validates an in-container mount path (SPEC §6.3): absolute,
// already clean, only [A-Za-z0-9._-] in each component (no spaces, so it is
// safe in an lxc.mount.entry line), no "." or ".." components, at most 255
// bytes, not "/" and not inside /proc, /sys, /dev or /run.
func ParseMountPath(s string) (MountPath, error) {
	bad := func(why string) (MountPath, error) {
		return MountPath{}, fmt.Errorf("%w: mount path %q: %s", ErrInvalidName, s, why)
	}
	if len(s) > 255 || !mountPathRe.MatchString(s) {
		return bad("use an absolute path of letters, digits, '.', '_' and '-'")
	}
	for _, part := range strings.Split(s[1:], "/") {
		if part == "." || part == ".." {
			return bad("no '.' or '..' components")
		}
	}
	for _, root := range []string{"/proc", "/sys", "/dev", "/run"} {
		if s == root || strings.HasPrefix(s, root+"/") {
			return bad("not inside " + root)
		}
	}
	return MountPath{s: s}, nil
}

// String returns the path.
func (p MountPath) String() string { return p.s }
