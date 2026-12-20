package guestfs

import (
	"errors"
	"fmt"
	"strings"
)

// The refusals this package raises, as VALUES a caller can match.
//
// They are exported because the adapter maps them to wire codes, and a match on
// an error string would be the second parser of a fact this package owns.

// ErrBadPath is the sentinel for a path the guest could not be asked to
// address: a relative path with no cwd, or a cwd that is not absolute. It is
// separate from PathEscapesBaseError so the handler can answer a malformed
// request (400 bad_request) and a containment refusal (400 path_escapes_base)
// with different codes.
var ErrBadPath error = errBadPath{}

// ErrCwdRequired is the refusal for a RELATIVE path with no cwd: there is no
// directory this backend will pick on the caller's behalf.
var ErrCwdRequired = fmt.Errorf("%w: cwd is required for a relative path: the SDK's filesystem calls "+
	"send only a path (filesystem.js:132), and this backend will not choose a directory the caller "+
	"did not name", ErrBadPath)

// errBadPath is the value ErrBadPath matches.
type errBadPath struct{}

func (errBadPath) Error() string { return "invalid path" }

// ErrNotFound is the sentinel for a guest path that does not exist. The read route
// maps it to 404: the SDK returns null for that status, so it is the DESIGNED
// answer for a missing file — and it is distinct from a guest failure, because a
// file that exists but could not be read must not be reported as absent.
var ErrNotFound = errors.New("no such file")

// ErrNoExec is the wiring fault a route reports when no exec seam was supplied.
// It is a programming error at wiring time, not a request error: without the seam
// nothing can reach a guest.
var ErrNoExec = errors.New("guestfs: no exec func wired")

// GuestFailure is a guest command that ran and refused. It is a TYPE rather than a
// sentinel because the message is the guest's and the exit code is the evidence;
// a caller renders it verbatim rather than reconstructing it from parts.
type GuestFailure struct {
	// Op names what was attempted, already shell-quoted for a message.
	Op string
	// ExitCode is the guest process's exit status.
	ExitCode int
	// Message is the guest's stderr, trimmed, or "no output".
	Message string
}

func (e *GuestFailure) Error() string {
	return fmt.Sprintf("%s: exit %d: %s", e.Op, e.ExitCode, e.Message)
}

// GuestFailureText is the message GuestFailure embeds, so a caller that builds its
// own error (a write refusal names the file it was installing) does not have to
// restate the stderr-or-"no output" rule.
func GuestFailureText(res ExecResult) string {
	msg := strings.TrimSpace(string(res.Stderr))
	if msg == "" {
		msg = "no output"
	}
	return msg
}
