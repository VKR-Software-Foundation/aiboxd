package guestfs

import (
	"aiboxd/internal/domain/guestfs/model"
	"aiboxd/internal/domain/guestfs/ports"
)

// The refusals this slice raises, aliased from the layer that declares them.
//
// They are exported because the adapter maps them to wire codes, and a match on
// an error string would be the second parser of a fact this package owns.
var (
	// ErrBadPath is the sentinel for a path the guest could not be asked to
	// address: a relative path with no cwd, or a cwd that is not absolute.
	ErrBadPath = model.ErrBadPath
	// ErrCwdRequired is the refusal for a RELATIVE path with no cwd.
	ErrCwdRequired = model.ErrCwdRequired
	// ErrNotFound is the sentinel for a guest path that does not exist.
	ErrNotFound = model.ErrNotFound
	// ErrNoExec is the wiring fault a route reports when no exec seam was supplied.
	ErrNoExec = model.ErrNoExec
	// ErrTooLarge reports that the archive's decompressed size exceeded a bound.
	ErrTooLarge = model.ErrTooLarge
	// ErrUnwritableName reports an entry whose name the container cannot express.
	ErrUnwritableName = model.ErrUnwritableName
	// ErrMisconfigured is the wiring-fault sentinel the slice's constructor panics with.
	ErrMisconfigured = ports.ErrMisconfigured
)

type (
	// GuestFailure is a guest command that ran and refused.
	GuestFailure = model.GuestFailure
	// PathEscapesBaseError names the entry that left the base.
	PathEscapesBaseError = model.PathEscapesBaseError
)

// GuestFailureText is the message GuestFailure embeds.
func GuestFailureText(res ExecResult) string { return model.GuestFailureText(res) }
