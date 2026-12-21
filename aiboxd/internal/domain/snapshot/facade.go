package snapshot

// The facade: every name the slice exports, aliased or forwarded from the layer
// that owns it. There is NO logic here — an alias is a compile-time renaming and a
// forward is a one-line call — so the layers stay the only place a rule lives and
// a caller outside the slice never has to know which layer a name moved to.
//
// aliases go one way: a caller importing aiboxd/internal/domain/snapshot gets the
// SAME type the layers use (model.Snapshot, ports.Deps, store.SnapshotRegistry, …),
// not a copy, which is what keeps a *snapshot.SnapshotRegistry assignable to a
// *store.SnapshotRegistry and back.

import (
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot/model"
	"aiboxd/internal/domain/snapshot/ports"
	"aiboxd/internal/domain/snapshot/store"
	"aiboxd/internal/domain/snapshot/usecase"
	"aiboxd/internal/shared/kernel"
)

// --- model: the record and its value types ---

type (
	// SnapshotStatus is the wire lifecycle of an explicit snapshot.
	SnapshotStatus = model.SnapshotStatus
	// Snapshot is one explicit snapshot record.
	Snapshot = model.Snapshot
	// SnapshotMetadata is the manifest written beside a snapshot's disk.
	SnapshotMetadata = model.SnapshotMetadata
	// SnapshotCommand is a request to snapshot one running session.
	SnapshotCommand = model.SnapshotCommand
	// SnapshotResult is what a snapshot session produced.
	SnapshotResult = model.SnapshotResult
)

const (
	// SnapshotStatusCreated is the status of a live snapshot.
	SnapshotStatusCreated = model.SnapshotStatusCreated
	// SnapshotStatusDeleted is the status of a deleted snapshot.
	SnapshotStatusDeleted = model.SnapshotStatusDeleted
)

// --- ports: the driven store interface and wiring bundle ---

type (
	// SnapshotStore is the explicit-snapshot disk store.
	SnapshotStore = ports.SnapshotStore
	// Deps is everything the snapshot slice needs, injected once at wiring time.
	Deps = ports.Deps
)

// --- store: the in-process registry ---

// SnapshotRegistry is the in-process record of the explicit snapshots that exist.
type SnapshotRegistry = store.SnapshotRegistry

// NewSnapshotRegistry returns an empty registry.
func NewSnapshotRegistry() *SnapshotRegistry { return store.NewSnapshotRegistry() }

// ValidateSnapshotID validates a snapshot id for callers outside the slice.
func ValidateSnapshotID(id string) error { return kernel.ValidateSnapshotID(id) }

// --- usecase: the snapshot verbs and the create-from-snapshot seam ---

// SnapshotService captures, reads and deletes explicit snapshots.
type SnapshotService = usecase.SnapshotService

// NewSnapshotService wires the service against deps and repo.
func NewSnapshotService(deps Deps, repo *sandbox.Repo) *SnapshotService {
	return usecase.NewSnapshotService(deps, repo)
}

// NewCreateSandbox wires a create use case and joins the create-from-snapshot
// seam.
func NewCreateSandbox(deps Deps) *sandbox.CreateSandbox {
	return usecase.NewCreateSandbox(deps)
}
