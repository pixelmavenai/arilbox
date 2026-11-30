package core

import "errors"

// Sentinel errors shared across packages. Wrap them with fmt.Errorf("...: %w", err)
// and check with errors.Is.
var (
	// ErrInvalidName means an identifier failed validation.
	ErrInvalidName = errors.New("invalid name")
	// ErrInvalidConfig means the configuration file is malformed or inconsistent.
	ErrInvalidConfig = errors.New("invalid config")
)
