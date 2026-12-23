package kernel

import "errors"

// ErrSnapshotNotFound names a lookup of a snapshot id that names no snapshot.
//
// It sits HERE, beside ErrInvalidSnapshotID and for the same reason: it is a fact
// about ONE entity that two slices each state, so it cannot live inside either
// one. internal/domain/snapshot/model imports internal/domain/sandbox, so the
// snapshot slice cannot import the sandbox slice at all; a sentinel declared in
// the snapshot slice would make the sandbox slice's alias the import cycle, and a
// second errors.New with the same text on the sandbox side would match nothing
// the adapters compare against — the 410 they map would silently become a 500.
//
// It is NOT distinct per slice the way ErrMisconfigured is. Two slices report a
// misconfiguration they were each handed, so matching one half must not match the
// other; "this id names no snapshot" is one fact about one entity, and a caller
// must be able to match it without knowing which slice noticed it.
var ErrSnapshotNotFound = errors.New("snapshot not found")
