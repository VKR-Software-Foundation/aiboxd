package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aiboxd/internal/domain/snapshot/model"
)

// ReapExpired reclaims the disk behind every created snapshot whose retention
// deadline has passed and clears the references to it. It returns how many
// snapshots were reclaimed.
//
// Each candidate is re-read under its snapshot lock: the list is only a hint,
// and a record that was deleted or whose deadline moved while this waited is
// skipped rather than trusting the earlier read. The lock order is the
// package's one: snapshot lock first, then the sandbox locks clearReferences
// takes.
//
// Failures are per id: a store delete that fails leaves that record created
// (still hidden and expired, so the next pass retries it) and the loop
// continues to the remaining ids. Every failure is joined into the returned
// error, alongside the count of the ids that DID succeed.
func (u *SnapshotService) ReapExpired(ctx context.Context) (int, error) {
	ids := u.deps.Registry.Expired(time.Now())
	reaped := 0
	var errs []error
	for _, id := range ids {
		release, err := u.deps.Locks.Acquire(ctx, snapshotLockKey(id))
		if err != nil {
			errs = append(errs, fmt.Errorf("reap snapshot %q: %w", id, err))
			continue
		}
		raw, gerr := u.deps.Registry.GetIncludingDeleted(id)
		if gerr != nil {
			release()
			continue
		}
		if raw.Status != model.SnapshotStatusCreated || !snapshotExpired(raw, time.Now()) {
			release()
			continue
		}
		_, rerr := u.reclaim(ctx, id)
		release()
		if rerr != nil {
			errs = append(errs, rerr)
			continue
		}
		reaped++
	}
	return reaped, errors.Join(errs...)
}

// snapshotExpired reports whether s has a non-zero retention deadline that has
// passed at now. It mirrors the registry's expiry rule for a record re-read
// under the snapshot lock.
func snapshotExpired(s model.Snapshot, now time.Time) bool {
	return !s.ExpiresAt.IsZero() && !now.Before(s.ExpiresAt)
}

// reclaim removes id's disk, marks its record deleted and clears every sandbox
// reference to it. The caller must hold the snapshot lock for id.
//
// The store delete runs FIRST: a failure leaves the record intact so the delete
// can be retried, because reporting a snapshot deleted while its disk remains
// would be a lie a client cannot see through.
func (u *SnapshotService) reclaim(ctx context.Context, id string) (model.Snapshot, error) {
	if err := u.deps.Snapshots.Delete(ctx, id); err != nil {
		return model.Snapshot{}, fmt.Errorf("delete snapshot %q: %w", id, err)
	}
	deleted, err := u.deps.Registry.MarkDeleted(id)
	if err != nil {
		return model.Snapshot{}, err
	}
	u.clearReferences(ctx, id)
	return deleted, nil
}
