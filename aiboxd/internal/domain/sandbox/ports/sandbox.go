package ports

import (
	"context"
	"time"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/shared/kernel"
)

// SandboxCounter reports how many sandboxes are live right now.
//
// It is the ONE fact admission needs, and it is a port rather than a method on the
// repository type because the use case must not depend on a concrete store: the
// question "how many are live" has the same answer for an in-process map and for a
// future durable catalogue, and the admission rule is written against the question.
//
// It is deliberately NOT "list them and count": admission runs on every create, and
// materialising every aggregate to count them would make the cheapest operation the
// most expensive one.
//
// A counter of 0 is a real answer (no sandbox is live), not an unknown. There is no
// "unknown" return: an implementation that cannot answer must not exist, which is
// why Deps refuses a nil one at wiring.
type SandboxCounter interface {
	// Live returns the number of sandboxes currently held.
	Live() int
}

// SandboxRepository is the counter PLUS the catalogue: the one place a use case
// both asks "is this id taken" and stores the aggregate it built.
//
// The create path must do both, and it must do them through this port rather than
// a type assertion on the concrete store. The assertion made the duplicate rule
// and the Put property of the BINARY's wiring: with any other implementation of
// the counter a create that succeeded was never stored (invisible to the next
// request) and a supplied id that was already held booted a second VM over the
// first aggregate. Both are rules of the use case, so the counter the use case is
// given must be able to answer them.
//
// It embeds SandboxCounter rather than extending a separate port because a
// repository is what makes a sandbox live: a store that could Get and Put but not
// count would be a catalogue admission cannot use, and the two questions must
// answer from one view.
//
// Get returns ErrSandboxNotFound (wrapped) for an id it does not hold; the
// duplicate rule depends on that, not on a bare error.
type SandboxRepository interface {
	SandboxCounter
	// Get returns the sandbox held under id, or an ErrSandboxNotFound error.
	Get(id string) (*model.Sandbox, error)
	// Put stores sb, replacing any aggregate already held under sb.ID().
	Put(sb *model.Sandbox)
	// Delete removes the aggregate held under id and notifies observers. An id
	// that is not held returns an ErrSandboxNotFound error (wrapped) so a
	// second delete is distinguishable from a success.
	Delete(id string) error
	// IDs returns the ids currently held, in no particular order.
	IDs() []string
}

// SnapshotSource is the create-from-snapshot seam: what a snapshot-side resolver
// can do for a create that names a source snapshot.
//
// It is declared HERE, not in the snapshot slice, because the create use case
// needs the verbs and that slice supplies the implementation (see
// internal/domain/snapshot/usecase/snapshot_source.go): the dependency points
// snapshot -> sandbox, never back. A create that names no source never calls any
// of them.
type SnapshotSource interface {
	// Resolve returns the source the caller locked, or an error.
	Resolve(snapshotID string) (SnapshotRef, error)
	// Restore reflinks the snapshot's disk to the new sandbox's writable and
	// returns that path. It is called under the snapshot lock.
	Restore(snapshotID, sandboxID string) (string, error)
	// Attest records, after a successful boot, which snapshot the sandbox was
	// created from. It runs under the sandbox lock.
	//
	// It returns the LIVE record the sandbox should record as its current source,
	// which is the owner's answer at attest time rather than the value resolved
	// before the boot: a snapshot deleted while the sandbox was booting must not be
	// recorded, and a ZERO value says exactly that — the boot succeeded, the source
	// is gone.
	//
	// It is one call and not two (a check, then a read) because the two answers
	// must come from the same observation: a caller that asked again could get a
	// different one, and would then record a snapshot the attestation just
	// refused.
	Attest(sandboxID, snapshotID string) (SnapshotAttestation, error)
}

// SnapshotAttestation is what a successful boot records about its source: the id to
// name, and the time it was captured.
//
// The two travel together because they come from ONE registry read. A caller that
// fetched the time from a second lookup could record a sandbox naming a snapshot
// that has since been replaced, which is the inconsistency Attest exists to
// prevent.
type SnapshotAttestation struct {
	// ID is the snapshot's id, empty when it is no longer addressable.
	ID string
	// SnapshottedAt is the time the snapshot was captured (its CreatedAt).
	SnapshottedAt time.Time
}

// SnapshotLockKey names the lock-table key a snapshot id is serialized under, so a
// snapshot id and a sandbox id of the same string do not contend.
//
// It forwards to kernel because BOTH slices must produce the same key: a
// create-from-snapshot and a delete/reap of the same id have to serialize, and two
// concatenations that drift would let a restore run against a tree being removed.
// It stays exported here because deps.Locks is wired into this slice's use cases;
// it carries no rule of its own.
func SnapshotLockKey(snapshotID string) string { return kernel.SnapshotLockKey(snapshotID) }

// SnapshotRef is the narrow view of a source snapshot the create path needs: an
// id to address the preserved disk and the image it booted.
type SnapshotRef struct {
	ID    string
	Image string
}

// UserIDs is the identity a sandbox's container was created as.
//
// It is a bare pair rather than a command type because this package sits BELOW
// the command slice: the command's boundary converts at its own edge, and a
// Command-typed field here would close the import cycle command -> ports -> command.
type UserIDs struct {
	UID uint32
	GID uint32
}

// MachineRegistry maps the opaque ref the aggregate records back to the runtime
// handle that owns it, and keeps the container identity that was resolved for it.
//
// It is a port rather than the concrete registry so the dependency runs one way:
// a use case states the four questions, and store.Machines (which satisfies this
// interface) is what a wiring injects. The aggregate deliberately carries only the
// ref, so the handle has to live somewhere the use cases can reach — this is that
// place.
type MachineRegistry interface {
	// Put records the handle Boot returned.
	Put(m Machine)
	// Get returns the handle for ref, or model.ErrMachineNotFound.
	Get(ref model.MachineRef) (Machine, error)
	// PutUser records the identity ref's container was created with.
	PutUser(ref model.MachineRef, ids UserIDs)
	// User returns the identity ref's container was created with, and whether one
	// was recorded. A false second return means the caller's zero value is the
	// answer — nothing is inferred.
	User(ref model.MachineRef) (UserIDs, bool)
	// Drop forgets a handle after its machine has been stopped.
	Drop(ref model.MachineRef)
}

// LockTable serializes the operations that must not interleave on one sandbox.
//
// It is a port for the same reason MachineRegistry is: store.Locks is what a
// wiring injects, and no layer below the use cases has to import the store to
// acquire a lock.
type LockTable interface {
	// Acquire takes the lock for sandboxID and returns its idempotent release,
	// or ctx.Err() when the wait was cancelled.
	Acquire(ctx context.Context, sandboxID string) (func(), error)
	// Held reports how many ids have a live or waiting holder. It is a leak
	// check, not a control.
	Held() int
}
