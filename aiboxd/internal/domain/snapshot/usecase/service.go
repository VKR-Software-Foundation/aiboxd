package usecase

import (
	"context"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot/model"
	"aiboxd/internal/domain/snapshot/ports"
)

// maxExpirationMS is the largest retention a request may name, in milliseconds:
// ten years.
//
// The lower bound is what matters for correctness — milliseconds become a
// time.Duration by multiplying by 1e6, so anything above MaxInt64/1e6 (~292
// years) wraps and names a deadline in the PAST. The horizon is set well below
// that so the rule a client reads is a retention rule, not an integer rule; the
// overflow test pins the ceiling it must stay under.
const maxExpirationMS int64 = 10 * 365 * 24 * 60 * 60 * 1000

// validateExpiration refuses a retention this backend cannot honour, before any
// side effect. Negative is a deadline that already passed; above the horizon is
// either a typo or a value whose unit conversion would wrap.
func validateExpiration(ms int64) error {
	switch {
	case ms < 0:
		return fmt.Errorf("%w: %d ms is negative", sandbox.ErrInvalidExpiration, ms)
	case ms > maxExpirationMS:
		return fmt.Errorf("%w: %d ms exceeds the %d ms (10 year) horizon",
			sandbox.ErrInvalidExpiration, ms, maxExpirationMS)
	}
	return nil
}

// SnapshotService captures, reads and deletes explicit snapshots.
//
// The lock ordering it obeys, and the only one anything in this package takes:
//
//	snapshot lock ("snapshot:<snapshotID>") → sandbox lock (<sandboxID>)
//
// DeleteSnapshot holds the snapshot lock for the whole delete and then takes each
// referencing sandbox's lock to clear the reference. SnapshotSession takes only
// the sandbox lock and touches the registry (which has its own mutex and takes no
// sandbox lock).
//
// CreateSandbox's FROM-SNAPSHOT path takes the snapshot lock too, and takes it
// BEFORE the new sandbox's lock, so it obeys the same order: it resolves the
// record, restores the disk, records the reference and stores the sandbox while
// still holding the snapshot lock, releasing it only after the Put. Taking them
// the other way (sandbox first, snapshot second) would deadlock against a delete
// that is clearing this sandbox's reference. An image-only create takes no
// snapshot lock at all: it names no snapshot to be deleted.
//
// The consequence is the invariant this table enforces: a delete and a
// create-from-the-same-snapshot are SERIALIZED. Either the create restores a disk
// that exists and the delete then clears the reference it recorded, or the delete
// wins and the create answers ErrSnapshotNotFound with no side effect — never a
// restore against a RemoveAll'd tree, and never a dangling currentSnapshotId.
type SnapshotService struct {
	deps ports.Deps
	repo *sandbox.Repo
}

// NewSnapshotService wires the service against deps and repo.
//
// It panics when deps.Validate() fails, like every other use case constructor.
// Deps.Validate() rejects a nil Snapshots store or a nil Registry, and the
// registry is a POINTER precisely so the service and create-from-snapshot share
// one table.
func NewSnapshotService(deps ports.Deps, repo *sandbox.Repo) *SnapshotService {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &SnapshotService{deps: deps, repo: repo}
}

// now is the service's time source: the injected clock when present, else the
// wall clock.
func (u *SnapshotService) now() time.Time {
	if u.deps.Now != nil {
		return u.deps.Now()
	}
	return time.Now()
}

// snapshotLockKey namespaces a snapshot id in the shared lock table.
//
// The colon is what makes this safe: sandbox and snapshot ids are both
// [A-Za-z0-9.-], so a bare snapshot id could name a sandbox and the two
// operations would serialize on one lock while each believed it was alone. ':' is
// not in either alphabet, so a key of this form can never be a sandbox id.
func snapshotLockKey(snapshotID string) string { return "snapshot:" + snapshotID }

// snapshotMetadataFor renders a Snapshot as the JSON written beside its disk.
func snapshotMetadataFor(s model.Snapshot) model.SnapshotMetadata {
	m := model.SnapshotMetadata{
		ID:              s.ID,
		SourceSessionID: s.SourceSessionID,
		SourceSandboxID: s.SourceSandboxID,
		Region:          s.Region,
		Image:           s.Image,
		SizeBytes:       s.SizeBytes,
		CreatedAt:       s.CreatedAt,
		CreationMethod:  s.CreationMethod,
		ParentID:        s.ParentID,
		Status:          s.Status,
	}
	if !s.ExpiresAt.IsZero() {
		t := s.ExpiresAt
		m.ExpiresAt = &t
	}
	return m
}

// GetSnapshot returns one created, unexpired snapshot, or ErrSnapshotNotFound.
func (u *SnapshotService) GetSnapshot(_ context.Context, id string) (model.Snapshot, error) {
	return u.deps.Registry.Get(id)
}

// ListSnapshots returns the created, unexpired snapshots, in id order.
func (u *SnapshotService) ListSnapshots(_ context.Context) ([]model.Snapshot, error) {
	return u.deps.Registry.List()
}

// settleFailed moves the sandbox to Failed and joins every reason — the ONE rule,
// in sandbox.SettleFailed (internal/domain/sandbox/usecase/errors.go), shared
// with the stop path — including ErrSandboxFailed, so the HTTP layer can render
// the failure as "exists, not bootable, clean it up by stopping it" rather than
// a server bug.
func (u *SnapshotService) settleFailed(sb *sandbox.Sandbox, errs []error) (*sandbox.Sandbox, error) {
	return sandbox.SettleFailed(sb, errs)
}
