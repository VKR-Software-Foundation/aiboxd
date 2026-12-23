package usecase

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot/model"
	"aiboxd/internal/domain/snapshot/store"
	"aiboxd/internal/shared/kernel"
)

// DeleteSnapshot removes a snapshot and every reference to it.
//
// The snapshot lock is taken FIRST and the sandbox locks after it, which is the
// one order this package takes (see SnapshotService). The alternative — clearing
// references first, then deleting — would leave a window in which a create reads
// a live record for a disk that is about to go.
//
// Deleting an explicit snapshot does NOT break a resume of the sandbox it came
// from: resume boots the sandbox's OWN preserved disk (sandboxes/<id>/
// snapshot.ext4), and the explicit snapshot is a separate copy under
// snapshots/<id>/. The reference is cleared because it would otherwise describe a
// disk a client can no longer fetch.
//
// A second delete names a snapshot that is gone: ErrSnapshotNotFound.
func (u *SnapshotService) DeleteSnapshot(ctx context.Context, id string) (model.Snapshot, error) {
	release, err := u.deps.Locks.Acquire(ctx, sandbox.SnapshotLockKey(id))
	if err != nil {
		return model.Snapshot{}, err
	}
	defer release()

	// The registry is the authority: already deleted and never created are the
	// same answer.
	if _, err := u.deps.Registry.Get(id); err != nil {
		// An EXPIRED snapshot is hidden from Get, but its disk is still on the
		// host. A client DELETE is one request that names it, so reclaim the
		// disk under the lock already held and still answer ErrSnapshotNotFound
		// (the wire stays 410). A deleted or never-created id has no raw record
		// in the created state and never reaches the store.
		raw, gerr := u.deps.Registry.GetIncludingDeleted(id)
		if gerr == nil && raw.Status == model.SnapshotStatusCreated &&
			kernel.SnapshotExpired(raw.ExpiresAt, u.now()) {
			if _, rerr := u.reclaim(ctx, id); rerr != nil {
				if u.deps.Logf != nil {
					u.deps.Logf("delete expired snapshot %q: %v (the reaper will retry)", id, rerr)
				}
			}
		}
		return model.Snapshot{}, err
	}

	deleted, err := u.reclaim(ctx, id)
	if err != nil {
		return model.Snapshot{}, err
	}
	return deleted, nil
}

// DeleteOrphanSnapshots removes every created snapshot captured from sandboxID
// that no remaining sandbox still references, and returns how many it removed.
//
// It is the deleteOrphanSnapshots=true half of DELETE /v2/sandboxes/{name}. The
// route runs it BEFORE the sandbox aggregate is removed so a cleanup failure
// changes nothing: DeleteSnapshot takes the snapshot lock and then the sandbox
// locks, and the route holds no lock across the two calls, so the one lock
// order is preserved without a deadlock.
//
// The sandbox being deleted is EXCLUDED from the in-use scan: it is still in
// the repository when this runs, and a snapshot captured from it that IT
// currently names must not keep itself alive through its own soon-to-be-gone
// record.
//
// A snapshot is "in use" when any remaining sandbox names it as its
// CurrentSnapshotID — a sandbox created from it, or one resumed from it. Such a
// snapshot is kept even when its source sandbox is gone: deleting it would
// break the sandbox that depends on it. A snapshot already marked deleted is not
// a candidate. Each candidate is removed through DeleteSnapshot so the reference
// clearing and the store reclaim are the same path an explicit delete takes.
//
// An expired snapshot still marked created is reclaimed by DeleteSnapshot under
// its lock and answered ErrSnapshotNotFound; that is success here, not a failure.
// Failures are joined and the loop continues to the remaining ids.
func (u *SnapshotService) DeleteOrphanSnapshots(ctx context.Context, sandboxID string) (int, error) {
	inUse := map[string]bool{}
	for _, id := range u.repo.IDs() {
		if id == sandboxID {
			continue
		}
		sb, err := u.repo.Get(id)
		if err != nil {
			continue
		}
		if snapID := sb.CurrentSnapshotID(); snapID != "" {
			inUse[snapID] = true
		}
	}

	var errs []error
	deleted := 0
	for _, rec := range u.deps.Registry.Records() {
		if rec.Status != model.SnapshotStatusCreated || rec.SourceSandboxID != sandboxID {
			continue
		}
		if inUse[rec.ID] {
			continue
		}
		if _, err := u.DeleteSnapshot(ctx, rec.ID); err != nil {
			if errors.Is(err, store.ErrSnapshotNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("delete orphan snapshot %q: %w", rec.ID, err))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(errs...)
}

// clearReferences forgets id on every sandbox that names it, under that
// sandbox's lock.
//
// The sandbox is re-read under its lock and the reference is only cleared if it
// still NAMES id: a sandbox that resumed (or was snapshotted again) while this
// waited has a different current snapshot, and clearing that one would describe a
// disk that does exist.
//
// ForgetSnapshot, not ClearSnapshot: it also clears stopReason when that reason is
// the snapshot's, in the same critical section. Without it a deleted snapshot left
// the session rendering stopReason "snapshot" and a stoppedAt with no snapshot id
// — a capture that no longer exists. The preserved disk is untouched, so the
// sandbox still resumes.
//
// A sandbox lock that cannot be taken (the request ended) is skipped: the
// reference to a deleted snapshot is stale mainly for rendering, and failing the
// delete the client asked for over a lock it cannot get would be worse than
// leaving one sandbox briefly naming a gone id. The skip is logged when a logger
// is wired.
func (u *SnapshotService) clearReferences(ctx context.Context, id string) {
	for _, sandboxID := range u.repo.IDs() {
		release, err := u.deps.Locks.Acquire(ctx, sandboxID)
		if err != nil {
			if u.deps.Logf != nil {
				u.deps.Logf("delete snapshot %q: could not clear the reference on %q (%v)",
					id, sandboxID, err)
			}
			continue
		}
		sb, gerr := u.repo.Get(sandboxID)
		if gerr == nil && sb.CurrentSnapshotID() == id {
			sb.ForgetSnapshot()
		}
		release()
	}
}
