package ports

import (
	"errors"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot/store"
)

// ErrMisconfigured is the wiring fault a constructor panics with. It is this
// slice's own name for the same condition sandbox.ErrMisconfigured states, and it
// is a DISTINCT value by decision: a slice reports what IT was handed, and a
// caller matching on the snapshot half must not silently match a lifecycle
// failure. internal/domain/snapshot/tests/sentinels_test.go pins both.
var ErrMisconfigured = errors.New("snapshot misconfigured")

// Deps is everything the snapshot slice needs, injected once at wiring time.
//
// It EMBEDS sandbox.Deps rather than restating its fields: a capture STOPS a
// sandbox, so it needs the same lifecycle ports every other lifecycle caller
// has. The lifecycle half is validated by sandbox.Deps.Validate; this type adds
// the explicit-snapshot store and its registry.
//
// # Why the store and registry are here
//
// A snapshot outlives the sandbox that produced it, is addressed by its own id,
// and is never consumed — a different lifecycle from the sandbox's own disk. The
// store and the table are therefore this slice's, and a lifecycle use case cannot
// reach them (they are not in sandbox.Deps).
type Deps struct {
	// Sandbox is the lifecycle half: Runtime, Network, GuestAgent, Artifacts,
	// IDs, Machines, Sandboxes, Capacity, Locks, Logf.
	sandbox.Deps

	// Snapshots is the explicit-snapshot disk store: the Create/Restore/Delete
	// pair the snapshot service and create-from-snapshot use. It is separate from
	// Artifacts because a snapshot outlives the sandbox that produced it and is
	// addressed by its own id.
	Snapshots SnapshotStore
	// Registry is the in-process record of the snapshots that exist. It is a
	// pointer rather than a value because every use case must MUTATE the one
	// table: the service puts a created snapshot, the delete marks it deleted,
	// and create-from-snapshot reads it to decide whether an id names anything.
	// A value copy per use case would be three tables and no agreement.
	Registry *store.SnapshotRegistry
	// Now supplies the clock used for snapshot timestamps and expiry checks.
	// A nil function (the default) means time.Now.
	Now func() time.Time
}

// Validate rejects a half-wired Deps at construction time rather than at the
// first request.
//
// The lifecycle half is validated by sandbox.Deps.Validate, which owns the rule
// for its fields; this function validates what this package added and then runs
// that, so a nil Snapshots is reported the same way a nil Runtime is.
func (d Deps) Validate() error {
	missing := ""
	switch {
	case d.Snapshots == nil:
		missing = "Snapshots"
	case d.Registry == nil:
		// Same reason as Locks: a registry a use case minted for itself would be
		// a second table, and create-from-snapshot would not see what the
		// snapshot service stored.
		missing = "Registry"
	}
	if missing != "" {
		return fmt.Errorf("%w: %s is nil", ErrMisconfigured, missing)
	}
	return d.Deps.Validate()
}
