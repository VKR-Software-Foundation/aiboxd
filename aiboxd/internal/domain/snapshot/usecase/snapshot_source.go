package usecase

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot/ports"
	"aiboxd/internal/domain/snapshot/store"
)

// snapshotSource is this slice's implementation of sandbox.SnapshotSource: the
// create-from-snapshot seam.
//
// The seam is declared in internal/domain/sandbox because the create use case that
// consumes it lives there and may not import this package (see
// internal/domain/sandbox/tests/imports_test.go). What it needs is narrow — an id, an
// image, a restore and an attestation — and everything behind those four verbs is
// THIS slice: the registry is the in-process record of which snapshots exist, and
// the store is the disk tree they live in.
//
// # Why the registry is read here and not passed as a Snapshot
//
// The create use case resolves the source EARLY, under the snapshot lock, so an
// id that names nothing is refused before anything is booted. Resolving to a
// record here keeps the decision in the package that owns the table: a create
// handed a stale record by its caller would boot a source a delete had already
// marked gone, and the two would disagree without anything failing to compile.
type snapshotSource struct {
	registry *store.SnapshotRegistry
	store    ports.SnapshotStore
}

// newSnapshotSource joins the registry and the store into the seam.
//
// It panics on a nil half for the same reason the use case constructors do: this
// is composition-root wiring, and a half-joined source would answer every
// source=... create with a nil dereference at the first Restore.
func newSnapshotSource(registry *store.SnapshotRegistry, store ports.SnapshotStore) *snapshotSource {
	if registry == nil {
		panic("snapshot: newSnapshotSource needs the snapshot registry")
	}
	if store == nil {
		panic("snapshot: newSnapshotSource needs the snapshot store")
	}
	return &snapshotSource{registry: registry, store: store}
}

// Resolve returns the snapshot a create names, narrowed to what the boot needs.
//
// The error is the registry's own: a deleted or unknown id is
// ErrSnapshotNotFound, which the HTTP layer renders as 410. Nothing is
// substituted for it — inventing an image would boot a sandbox from a disk that
// is not there.
func (s *snapshotSource) Resolve(snapshotID string) (sandbox.SnapshotRef, error) {
	snap, err := s.registry.Get(snapshotID)
	if err != nil {
		return sandbox.SnapshotRef{}, err
	}
	return sandbox.SnapshotRef{ID: snap.ID, Image: snap.Image}, nil
}

// Restore reflinks the snapshot's rootfs to the new sandbox's writable.
//
// It runs under the SNAPSHOT lock, which the create use case holds for the whole
// create through the final Put. That is what makes it safe against a concurrent
// DeleteSnapshot: either the create finishes and stores its reference (the
// delete then sees and clears it), or the delete wins and Resolve already refused.
func (s *snapshotSource) Restore(snapshotID, sandboxID string) (string, error) {
	// The context is background here on purpose, and it is the one place in this
	// package where that is right: the use case runs Restore inside the create's
	// own teardown-scoped sequencing, which has already decided that a client
	// hang-up must not cancel it (see sandbox.Teardown). Handing the request
	// context down would re-open the window that decision closed.
	path, err := s.store.Restore(context.Background(), snapshotID, sandboxID)
	if err != nil {
		return "", fmt.Errorf("restore snapshot %q: %w", snapshotID, err)
	}
	return path, nil
}

// Attest records, after a successful boot, that sandboxID was created from
// snapshotID.
//
// The registry's CURRENT answer decides, not the value resolved earlier: a source
// deleted while the sandbox was booting must not be reported as its current one,
// because the disk that names it is being removed. A snapshot that is gone by now
// is therefore NOT an error — the sandbox is Ready and its source is simply no
// longer addressable — while any other registry failure is.
//
// The capture time is returned beside the id from this same read, so the caller
// records a source and its time that provably came from one observation.
func (s *snapshotSource) Attest(sandboxID, snapshotID string) (sandbox.SnapshotAttestation, error) {
	snap, err := s.registry.Get(snapshotID)
	if err != nil {
		if errors.Is(err, store.ErrSnapshotNotFound) {
			return sandbox.SnapshotAttestation{}, nil
		}
		return sandbox.SnapshotAttestation{}, fmt.Errorf("attest snapshot %q for %q: %w", snapshotID, sandboxID, err)
	}
	return sandbox.SnapshotAttestation{ID: snap.ID, SnapshottedAt: snap.CreatedAt}, nil
}

// NewCreateSandbox wires a create use case and joins the create-from-snapshot
// seam.
//
// A create cannot be wired without it: the seam is this slice's (the registry and
// the store are here), and a create that never received one answers "this backend
// serves no snapshots" for every source=... request — the wiring is the only
// thing that distinguishes the two, so it is expressed once, here, rather than
// remembered by every caller.
func NewCreateSandbox(deps ports.Deps) *sandbox.CreateSandbox {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	create := sandbox.NewCreateSandbox(deps.Deps)
	return create.WithSnapshotSource(newSnapshotSource(deps.Registry, deps.Snapshots))
}
