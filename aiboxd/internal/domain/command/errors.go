package command

import "errors"

// The sentinels this package RAISES.
//
// A command verb does not invent a refusal: the STATE refusals it returns are
// sandbox's (ErrSandboxStopped, ErrSandboxStopping, ErrSandboxSnapshotting,
// ErrSandboxFailed, ErrSandboxNotResumable, ErrNotReady), because the state is the
// lifecycle's fact and the HTTP layer maps those to the resume signal. What this
// package states is the WIRING fault, and only so a constructor can panic with a
// name that points here rather than at a lifecycle rule.
//
// ErrMisconfigured is a DISTINCT value by decision: a slice reports what IT was
// handed, and a caller matching on the command half must not silently match a
// lifecycle failure. internal/command/tests/sentinels_test.go pins it.
var ErrMisconfigured = errors.New("command misconfigured")
