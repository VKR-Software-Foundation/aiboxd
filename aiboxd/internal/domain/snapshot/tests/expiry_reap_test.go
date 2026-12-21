package tests

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// Expired snapshots are hidden from every client-facing reader, but hiding a
// record does not reclaim the rootfs copy behind it. These tests pin the two
// reclaim paths: the periodic reaper and a client DELETE of an expired id.

// TestSnapshotRegistryExpiredListsOnlyCreatedExpiredSorted pins the registry
// query the reaper runs: created records whose non-zero deadline has passed,
// sorted by id, and never a deleted, future or zero-deadline one.
func TestSnapshotRegistryExpiredListsOnlyCreatedExpiredSorted(t *testing.T) {
	r := snapshot.NewSnapshotRegistry()
	now := time.Now().UTC()
	r.Put(snapshot.Snapshot{ID: "snap-zero", Status: snapshot.SnapshotStatusCreated})
	r.Put(snapshot.Snapshot{ID: "snap-future", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now.Add(time.Hour)})
	r.Put(snapshot.Snapshot{ID: "snap-expired-b", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now.Add(-time.Hour)})
	r.Put(snapshot.Snapshot{ID: "snap-expired-a", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now.Add(-time.Minute)})
	r.Put(snapshot.Snapshot{ID: "snap-expired-boundary", Status: snapshot.SnapshotStatusCreated, ExpiresAt: now})
	r.Put(snapshot.Snapshot{ID: "snap-deleted", Status: snapshot.SnapshotStatusDeleted, ExpiresAt: now.Add(-time.Hour)})

	want := []string{"snap-expired-a", "snap-expired-b", "snap-expired-boundary"}
	if got := r.Expired(now); !reflect.DeepEqual(got, want) {
		t.Fatalf("Expired = %v, want %v", got, want)
	}
}

// TestReapExpiredReclaimsExpiredAndClearsReference uses the real capture path:
// the sandbox's currentSnapshotId is a real reference to the captured snapshot,
// and moving that record's deadline into the past is the state the reaper sees.
// It reclaims the disk, marks the record deleted, clears the reference, and
// leaves every non-expired or already-deleted record untouched.
func TestReapExpiredReclaimsExpiredAndClearsReference(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(),
		snapshot.SnapshotCommand{SessionID: sb.CurrentSessionID(), Expiration: 1})
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	expired := res.Snapshot
	if expired.ExpiresAt.IsZero() {
		t.Fatal("setup: a capture with an expiration has a zero deadline")
	}
	if got := sb.CurrentSnapshotID(); got != expired.ID {
		t.Fatalf("setup: CurrentSnapshotID = %q, want %q", got, expired.ID)
	}
	if !h.snapshots.HasSnapshot(expired.ID) {
		t.Fatal("setup: the store does not hold the captured snapshot")
	}
	expired.ExpiresAt = time.Now().UTC().Add(-time.Hour)
	h.registry.Put(expired)

	now := time.Now().UTC()
	untouched := []string{"snap-zero", "snap-future", "snap-deleted"}
	h.registry.Put(snapshot.Snapshot{ID: "snap-zero", Status: snapshot.SnapshotStatusCreated})
	h.registry.Put(snapshot.Snapshot{
		ID:        "snap-future",
		Status:    snapshot.SnapshotStatusCreated,
		ExpiresAt: now.Add(time.Hour),
	})
	h.registry.Put(snapshot.Snapshot{
		ID:        "snap-deleted",
		Status:    snapshot.SnapshotStatusDeleted,
		ExpiresAt: now.Add(-time.Hour),
	})
	for _, id := range untouched {
		h.snapshots.Seed(id, []byte(`{}`))
	}

	n, err := uc.ReapExpired(context.Background())
	if err != nil {
		t.Fatalf("ReapExpired: %v", err)
	}
	if n != 1 {
		t.Fatalf("ReapExpired count = %d, want 1", n)
	}
	if h.snapshots.HasSnapshot(expired.ID) {
		t.Fatal("the expired snapshot's disk survived ReapExpired")
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, []string{expired.ID}) {
		t.Fatalf("store Delete calls = %v, want [%s]", got, expired.ID)
	}
	raw, err := h.registry.GetIncludingDeleted(expired.ID)
	if err != nil {
		t.Fatalf("GetIncludingDeleted(%s): %v", expired.ID, err)
	}
	if raw.Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("record status = %q, want %q", raw.Status, snapshot.SnapshotStatusDeleted)
	}
	if _, err := uc.GetSnapshot(context.Background(), expired.ID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("GetSnapshot(expired) = %v, want ErrSnapshotNotFound", err)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty: the reaper must clear the reference", got)
	}
	if !sb.SnapshottedAt().IsZero() {
		t.Fatalf("SnapshottedAt = %v, want zero after the reaper cleared the reference", sb.SnapshottedAt())
	}
	for _, id := range untouched {
		if !h.snapshots.HasSnapshot(id) {
			t.Errorf("ReapExpired removed untouched snapshot %q", id)
		}
	}

	n, err = uc.ReapExpired(context.Background())
	if err != nil {
		t.Fatalf("second ReapExpired: %v", err)
	}
	if n != 0 {
		t.Fatalf("second ReapExpired count = %d, want 0", n)
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, []string{expired.ID}) {
		t.Fatalf("store Delete calls after second reap = %v, want only [%s]", got, expired.ID)
	}
}

// TestReapExpiredContinuesPastAStoreFailure: one disk delete that fails must
// leave its record created (still expired and hidden), must not stop the loop,
// and must be retried on the next pass.
func TestReapExpiredContinuesPastAStoreFailure(t *testing.T) {
	h := newHarness()
	now := time.Now().UTC()
	ids := []string{"snap-a", "snap-b"}
	for _, id := range ids {
		h.registry.Put(snapshot.Snapshot{
			ID:        id,
			Status:    snapshot.SnapshotStatusCreated,
			ExpiresAt: now.Add(-time.Hour),
		})
		h.snapshots.Seed(id, []byte(`{}`))
	}
	uc := h.newSnapshotter(sandbox.NewRepo())
	boom := errors.New("disk busy")
	h.snapshots.DeleteErr = boom

	n, err := uc.ReapExpired(context.Background())
	if n != 0 {
		t.Fatalf("ReapExpired count = %d, want 0 on a store failure", n)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("ReapExpired err = %v, want the store failure", err)
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, ids) {
		t.Fatalf("store Delete attempts = %v, want %v: one failure must not stop the loop", got, ids)
	}
	for _, id := range ids {
		raw, gerr := h.registry.GetIncludingDeleted(id)
		if gerr != nil {
			t.Fatalf("GetIncludingDeleted(%s): %v", id, gerr)
		}
		if raw.Status != snapshot.SnapshotStatusCreated {
			t.Fatalf("%s status = %q, want created: a failed disk delete must leave the record intact", id, raw.Status)
		}
		if !h.snapshots.HasSnapshot(id) {
			t.Fatalf("%s disk vanished after a failed delete", id)
		}
	}

	h.snapshots.DeleteErr = nil
	n, err = uc.ReapExpired(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("retry ReapExpired = %d, %v; want 2, nil", n, err)
	}
	for _, id := range ids {
		if h.snapshots.HasSnapshot(id) {
			t.Fatalf("%s disk survived the retry", id)
		}
		raw, _ := h.registry.GetIncludingDeleted(id)
		if raw.Status != snapshot.SnapshotStatusDeleted {
			t.Fatalf("%s status = %q after retry, want deleted", id, raw.Status)
		}
	}
}

// TestDeleteSnapshotOnExpiredReclaimsDiskAndStillAnswers410: DELETE of an
// expired id still answers ErrSnapshotNotFound (the wire stays 410), but the
// disk is reclaimed once. A second DELETE and a never-created id never reach
// the store.
func TestDeleteSnapshotOnExpiredReclaimsDiskAndStillAnswers410(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(),
		snapshot.SnapshotCommand{SessionID: sb.CurrentSessionID(), Expiration: 1})
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	expired := res.Snapshot
	expired.ExpiresAt = time.Now().UTC().Add(-time.Hour)
	h.registry.Put(expired)
	if !h.snapshots.HasSnapshot(expired.ID) {
		t.Fatal("setup: the store does not hold the captured snapshot")
	}

	if _, err := uc.DeleteSnapshot(context.Background(), expired.ID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("DeleteSnapshot(expired) = %v, want ErrSnapshotNotFound", err)
	}
	if h.snapshots.HasSnapshot(expired.ID) {
		t.Fatal("DELETE of an expired snapshot left its disk behind")
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, []string{expired.ID}) {
		t.Fatalf("store Delete calls = %v, want [%s]", got, expired.ID)
	}
	raw, err := h.registry.GetIncludingDeleted(expired.ID)
	if err != nil {
		t.Fatalf("GetIncludingDeleted(%s): %v", expired.ID, err)
	}
	if raw.Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("record status = %q, want %q", raw.Status, snapshot.SnapshotStatusDeleted)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty after the expired delete reclaimed the disk", got)
	}

	if _, err := uc.DeleteSnapshot(context.Background(), expired.ID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("second DeleteSnapshot = %v, want ErrSnapshotNotFound", err)
	}
	if _, err := uc.DeleteSnapshot(context.Background(), "snap-never"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("DeleteSnapshot(never) = %v, want ErrSnapshotNotFound", err)
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, []string{expired.ID}) {
		t.Fatalf("store Delete calls = %v, want only [%s]: deleted and missing ids must not reach the store",
			got, expired.ID)
	}
}

// TestDeleteSnapshotExpiredStoreFailureStill410AndReaperRetries: a disk delete
// that fails during DELETE of an expired id is logged, leaves the record
// created and the reference intact, still answers ErrSnapshotNotFound, and the
// reaper reclaims it on the next pass.
func TestDeleteSnapshotExpiredStoreFailureStill410AndReaperRetries(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	var logs []string
	d := h.deps()
	d.Logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	uc := snapshot.NewSnapshotService(d, repo)

	res, err := uc.SnapshotSession(context.Background(),
		snapshot.SnapshotCommand{SessionID: sb.CurrentSessionID(), Expiration: 1})
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	expired := res.Snapshot
	expired.ExpiresAt = time.Now().UTC().Add(-time.Hour)
	h.registry.Put(expired)

	boom := errors.New("disk busy")
	h.snapshots.DeleteErr = boom
	if _, err := uc.DeleteSnapshot(context.Background(), expired.ID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("DeleteSnapshot(expired) with a store failure = %v, want ErrSnapshotNotFound", err)
	}
	if len(logs) == 0 {
		t.Fatal("the failed reclaim was not logged")
	}
	raw, err := h.registry.GetIncludingDeleted(expired.ID)
	if err != nil {
		t.Fatalf("GetIncludingDeleted(%s): %v", expired.ID, err)
	}
	if raw.Status != snapshot.SnapshotStatusCreated {
		t.Fatalf("record status = %q, want created: the reaper must be able to retry", raw.Status)
	}
	if got := sb.CurrentSnapshotID(); got != expired.ID {
		t.Fatalf("CurrentSnapshotID = %q, want %q: a failed reclaim must not clear the reference", got, expired.ID)
	}

	h.snapshots.DeleteErr = nil
	n, err := uc.ReapExpired(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("ReapExpired retry = %d, %v; want 1, nil", n, err)
	}
	if h.snapshots.HasSnapshot(expired.ID) {
		t.Fatal("the reaper did not reclaim the expired disk on retry")
	}
}
