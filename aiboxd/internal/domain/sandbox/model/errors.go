package model

import "errors"

var (
	ErrInvalidID         = errors.New("invalid sandbox id")
	ErrInvalidState      = errors.New("invalid sandbox state")
	ErrInvalidTransition = errors.New("illegal state transition")
	ErrNotReady          = errors.New("sandbox is not ready")
	ErrInvalidMemory     = errors.New("invalid memory")
	ErrInvalidVCPUs      = errors.New("invalid vcpu count")
	ErrInvalidResources  = errors.New("invalid sandbox resources")
	ErrInvalidAttachment = errors.New("invalid network attachment")
	ErrSandboxNotFound   = errors.New("sandbox not found")
	ErrMachineNotFound   = errors.New("machine not found")

	// ErrInvalidSnapshotID lives in internal/shared/kernel: two slices validate a
	// snapshot id (this aggregate's snapshot reference and the snapshot slice's
	// own id) and neither may import the other, so the rule has one owner below
	// them. See kernel.ValidateSnapshotID.

	// ErrInvalidCapacity is a -max-sandboxes value that is not a limit: a
	// negative number. It is refused rather than clamped or read as
	// "unlimited", so the one plausible typo (-1) cannot silently remove the
	// limit it was meant to state.
	ErrInvalidCapacity = errors.New("invalid sandbox capacity")

	// ErrInvalidExpiration names a snapshot retention the backend cannot honour:
	// negative, or so large that converting it from milliseconds to a duration
	// overflows and would produce a deadline in the past.
	//
	// It lives here, next to the other request-value refusals, so the HTTP
	// adapter can map it without importing the use cases' package: the adapter's
	// imports are the domain slices and its own subpackages.
	ErrInvalidExpiration = errors.New("invalid snapshot expiration")

	// ErrInvalidPort names a port declaration outside 1..65535.
	ErrInvalidPort = errors.New("invalid port")

	// ErrInvalidEnv names an environment KEY outside [A-Za-z_][A-Za-z0-9_]*.
	// Values are unrestricted: the OCI spec joins KEY=VALUE verbatim, so only
	// the key can corrupt the container environment.
	ErrInvalidEnv = errors.New("invalid env key")
)
