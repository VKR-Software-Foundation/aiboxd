package snapshot

import "errors"

// The sentinels this package RAISES.
//
// ErrSnapshotNotFound names a snapshot-scoped lookup with no snapshot. It is
// raised by the registry (a deleted or never-created id) and by the service (a
// delete of an id that is gone).
//
// The HTTP layer renders it as 410 snapshot_not_found ONLY on the
// snapshot-scoped routes. On a sandbox route the resume signal is
// sandbox.ErrSandboxStopped instead, because the fact a client can act on is
// "the sandbox stopped", not "a snapshot vanished".
var ErrSnapshotNotFound = errors.New("snapshot not found")

// ErrMisconfigured is the wiring fault a constructor panics with. It is this
// slice's own name for the same condition sandbox.ErrMisconfigured states, and it
// is a DISTINCT value by decision: a slice reports what IT was handed, and a
// caller matching on the snapshot half must not silently match a lifecycle
// failure. internal/contexts/snapshot/tests/sentinels_test.go pins both.
var ErrMisconfigured = errors.New("snapshot misconfigured")
