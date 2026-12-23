package tests

import (
	"testing"
	"time"

	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/domain/snapshot/store"
	"aiboxd/internal/shared/kernel"
)

// "Expired" decides two things that must never disagree: whether the registry
// hides a snapshot from clients (Get, List, Live) and whether the reaper or a
// delete reclaims the disk behind it. It was implemented twice, byte for byte —
// store.expired and usecase.snapshotExpired — with a comment admitting the second
// "mirrors" the first.
//
// There was no red step to write: the extraction is byte-identical, so no
// behaviour changed and no test could have failed first. The behaviour is pinned
// instead, by an equivalence table against the rule the two copies spelled out,
// and by a check that the registry actually asks it.

// TestSnapshotExpiredMatchesTheRuleItReplaced pins kernel.SnapshotExpired against
// the exact expression the two deleted copies used, on both sides of each
// boundary. The boundary matters: a deadline equal to now is EXPIRED
// (!now.Before(deadline)), and a zero deadline never expires.
func TestSnapshotExpiredMatchesTheRuleItReplaced(t *testing.T) {
	now := time.Date(2026, time.December, 23, 12, 0, 0, 0, time.UTC)
	// legacy is the body both removed copies carried, verbatim.
	legacy := func(expiresAt, at time.Time) bool {
		return !expiresAt.IsZero() && !at.Before(expiresAt)
	}
	deadlines := []time.Time{
		{},                                   // zero: no expiry
		now.Add(-time.Nanosecond),            // just past
		now,                                  // exactly now: expired
		now.Add(time.Nanosecond),             // just future
		now.Add(-100 * 365 * 24 * time.Hour), // far past
		now.Add(100 * 365 * 24 * time.Hour),  // far future
	}
	for _, d := range deadlines {
		if got, want := kernel.SnapshotExpired(d, now), legacy(d, now); got != want {
			t.Errorf("SnapshotExpired(%v) = %v, want %v (the rule it replaced)", d, got, want)
		}
	}
	if !kernel.SnapshotExpired(now, now) {
		t.Error("a deadline exactly at now is not expired: the rule is !now.Before(deadline)")
	}
	if kernel.SnapshotExpired(time.Time{}, now) {
		t.Error("a zero deadline expired: zero means no expiry")
	}
}

// TestRegistryAndTheSharedRuleAgree drives the REGISTRY, not the function: a
// record the shared rule calls expired must be hidden from Get and absent from
// List and Expired, and an unexpired one must be visible from all three. This is
// what actually catches a registry that stops asking the one rule.
func TestRegistryAndTheSharedRuleAgree(t *testing.T) {
	now := time.Date(2026, time.December, 23, 12, 0, 0, 0, time.UTC)
	// The store package, not the facade: WithClock is a store-level testing seam
	// and widening the slice's public surface for a test would be a different
	// change. The harness already reaches stores directly.
	r := store.NewSnapshotRegistry(store.WithClock(func() time.Time { return now }))

	records := []snapshot.Snapshot{
		{ID: "snap-zero", Status: snapshot.SnapshotStatusCreated},
		{ID: "snap-edges-now", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now},
		{ID: "snap-past", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now.Add(-time.Second)},
		{ID: "snap-future", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now.Add(time.Second)},
	}
	for _, s := range records {
		r.Put(s)
	}

	list, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	listed := map[string]bool{}
	for _, s := range list {
		listed[s.ID] = true
	}
	reapable := map[string]bool{}
	for _, id := range r.Expired(now) {
		reapable[id] = true
	}

	for _, s := range records {
		expired := kernel.SnapshotExpired(s.ExpiresAt, now)
		if _, err := r.Get(s.ID); (err != nil) != expired {
			t.Errorf("Get(%s): err = %v, but the shared rule says expired=%v", s.ID, err, expired)
		}
		if listed[s.ID] == expired {
			t.Errorf("%s: List visibility = %v, but the shared rule says expired=%v",
				s.ID, listed[s.ID], expired)
		}
		if reapable[s.ID] != expired {
			t.Errorf("%s: reaper candidate = %v, but the shared rule says expired=%v",
				s.ID, reapable[s.ID], expired)
		}
	}
}
