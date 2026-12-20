package support

import (
	"context"

	"aiboxd/internal/contexts/snapshot"
)

// BlockingSnapshotStore wraps a snapshot.SnapshotStore and lets a test hold ONE store call
// while another operation is attempted, so the serialization an upper layer
// promises (a lock, an ordering rule) can be asserted instead of assumed.
//
// It exists because the review finding it guards is a RACE: "a delete can remove
// the snapshot between the resolve and the restore". A test that only observes the
// final state passes against the buggy code as often as not. Holding the store
// call makes the window deterministic.
//
// Every hook is nil by default, so an unset wrapper behaves exactly like the store
// it wraps.
type BlockingSnapshotStore struct {
	snapshot.SnapshotStore

	// BeforeRestore, BeforeDelete are called with the call's ids BEFORE the store
	// is touched. A test blocks inside one to park that call.
	BeforeRestore func(snapshotID, sandboxID string)
	BeforeDelete  func(snapshotID string)
	// AfterDelete is called AFTER the store removed the snapshot and before it
	// returns, so a test can observe the state a concurrent create would meet.
	AfterDelete func(snapshotID string)
}

var _ snapshot.SnapshotStore = (*BlockingSnapshotStore)(nil)

func (s *BlockingSnapshotStore) Create(ctx context.Context, snapshotID, sandboxID string, meta []byte) (int64, error) {
	return s.SnapshotStore.Create(ctx, snapshotID, sandboxID, meta)
}

func (s *BlockingSnapshotStore) Restore(ctx context.Context, snapshotID, sandboxID string) (string, error) {
	if s.BeforeRestore != nil {
		s.BeforeRestore(snapshotID, sandboxID)
	}
	return s.SnapshotStore.Restore(ctx, snapshotID, sandboxID)
}

func (s *BlockingSnapshotStore) Delete(ctx context.Context, snapshotID string) error {
	if s.BeforeDelete != nil {
		s.BeforeDelete(snapshotID)
	}
	err := s.SnapshotStore.Delete(ctx, snapshotID)
	if s.AfterDelete != nil {
		s.AfterDelete(snapshotID)
	}
	return err
}
