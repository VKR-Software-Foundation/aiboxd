package snapshot

import (
	"aiboxd/internal/domain/snapshot/ports"
	"aiboxd/internal/domain/snapshot/store"
)

// The sentinels this slice RAISES, aliased from the layer that declares them.
//
// ErrSnapshotNotFound is the registry's (store) sentinel for a snapshot-scoped
// lookup with no snapshot. The HTTP layer renders it as 410 snapshot_not_found
// ONLY on the snapshot-scoped routes; on a sandbox route the resume signal is
// sandbox.ErrSandboxStopped instead.
//
// ErrMisconfigured is the wiring fault a constructor panics with, declared in
// ports because Deps.Validate raises it. It is a DISTINCT value by decision: a
// slice reports what IT was handed, and a caller matching on the snapshot half
// must not silently match a lifecycle failure.
// internal/domain/snapshot/tests/sentinels_test.go pins both.
var (
	ErrSnapshotNotFound = store.ErrSnapshotNotFound
	ErrMisconfigured    = ports.ErrMisconfigured
)
