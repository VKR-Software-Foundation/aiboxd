package boot

import "aiboxd/internal/adapters/outbound/runtime/firecracker/config"

// The sentinels Boot returns, re-exported here so the launch path's own tests
// and callers can name them without importing config. They are the same values
// config defines: this is an alias, not a second error.
var (
	// ErrInvalidSpec is wrapped by every rejection of a boot spec.
	ErrInvalidSpec = config.ErrInvalidSpec
	// ErrPidFileMissing is returned when the jailer wrote no usable pid file.
	ErrPidFileMissing = config.ErrPidFileMissing
	// ErrProcessSurvived is returned when a cleanup could not stop its process.
	ErrProcessSurvived = config.ErrProcessSurvived
	// ErrInvalidRef is returned for a MachineRef that is not a pid.
	ErrInvalidRef = config.ErrInvalidRef
)

// JailerExitError reports a jailer that exited before its pid file appeared.
type JailerExitError = config.JailerExitError

// Config is the adapter's configuration, aliased so the launch path's tests
// build one value without importing config.
type Config = config.Config
