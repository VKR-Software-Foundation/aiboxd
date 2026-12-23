package kernel

import "time"

// SnapshotExpired reports whether a retention deadline that may be zero has
// passed at now. A zero deadline means no expiry.
//
// It lives HERE because "expired" must mean ONE thing and both ends of the
// snapshot slice ask it: the registry uses it to hide a snapshot from Get and
// List, the reaper uses it to choose what to reclaim, and a delete re-checks
// under the lock with it. Two copies that drift leave a snapshot hidden from
// clients and never reclaimed (a permanent disk leak), or reclaimed while a
// client can still name it.
//
// It takes the DEADLINE rather than the snapshot record because the record type
// lives in a slice that imports internal/domain/sandbox, and taking it here would
// be the cycle. Nobody loses anything: the rule is entirely about the deadline.
//
// The body is byte-identical to the two copies it replaced; the extraction is
// behaviour-preserving and is pinned by an equivalence test rather than a red
// step.
func SnapshotExpired(expiresAt, now time.Time) bool {
	return !expiresAt.IsZero() && !now.Before(expiresAt)
}
