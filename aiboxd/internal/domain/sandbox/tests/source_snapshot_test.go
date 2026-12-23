package tests

import (
	"errors"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
)

// TestSetSourceSnapshotRecordsThePairInOneMutation pins the create-from-snapshot
// invariant: the source id and its capture time come from ONE registry read and
// are applied by ONE mutate, so no onChange observer (or reader) sees the id
// with the previous time or the new time with the previous id.
func TestSetSourceSnapshotRecordsThePairInOneMutation(t *testing.T) {
	sb := newTestSandbox(t)
	moveTo(t, sb, sandbox.StateReady)
	oldAt := mustTime(t)
	if err := sb.SetSourceSnapshot("snap-old", oldAt); err != nil {
		t.Fatalf("setup SetSourceSnapshot: %v", err)
	}
	newAt := oldAt.Add(time.Hour)

	var observed []sandbox.Record
	sb.SetOnChange(func() { observed = append(observed, sb.Record()) })

	if err := sb.SetSourceSnapshot("snap-new", newAt); err != nil {
		t.Fatalf("SetSourceSnapshot: %v", err)
	}
	if len(observed) != 1 {
		t.Fatalf("onChange fired %d time(s), want 1: the id and capture time must be one mutation", len(observed))
	}
	if got := observed[0]; got.CurrentSnapshotID != "snap-new" || !got.SnapshottedAt.Equal(newAt) {
		t.Fatalf("mutation observed half-set: id=%q at=%v, want snap-new and %v",
			got.CurrentSnapshotID, got.SnapshottedAt, newAt)
	}
	rec := sb.Record()
	if rec.CurrentSnapshotID != "snap-new" || !rec.SnapshottedAt.Equal(newAt) {
		t.Fatalf("Record = id %q at %v, want snap-new and %v", rec.CurrentSnapshotID, rec.SnapshottedAt, newAt)
	}
}

// TestSetSourceSnapshotRefusesWithoutApplyingEitherField: the method keeps
// SetCurrentSnapshot's booted-state guard and validates the id before the
// mutation, and a refusal applies neither field.
func TestSetSourceSnapshotRefusesWithoutApplyingEitherField(t *testing.T) {
	at := mustTime(t)

	pending := newTestSandbox(t)
	calls := 0
	pending.SetOnChange(func() { calls++ })
	if err := pending.SetSourceSnapshot("snap-1", at); !errors.Is(err, sandbox.ErrInvalidTransition) {
		t.Fatalf("SetSourceSnapshot from Pending = %v, want ErrInvalidTransition", err)
	}
	if rec := pending.Record(); rec.CurrentSnapshotID != "" || !rec.SnapshottedAt.IsZero() {
		t.Fatalf("refused SetSourceSnapshot applied id=%q at=%v", rec.CurrentSnapshotID, rec.SnapshottedAt)
	}
	if calls != 0 {
		t.Fatalf("refused SetSourceSnapshot fired onChange %d time(s), want 0", calls)
	}

	ready := newTestSandbox(t)
	moveTo(t, ready, sandbox.StateReady)
	oldAt := mustTime(t)
	if err := ready.SetSourceSnapshot("snap-old", oldAt); err != nil {
		t.Fatalf("setup SetSourceSnapshot: %v", err)
	}
	if err := ready.SetSourceSnapshot("../bad", at.Add(time.Hour)); err == nil {
		t.Fatal("SetSourceSnapshot(traversal id) = nil, want refusal")
	}
	if rec := ready.Record(); rec.CurrentSnapshotID != "snap-old" || !rec.SnapshottedAt.Equal(oldAt) {
		t.Fatalf("refused invalid id changed the pair: id=%q at=%v, want snap-old and %v",
			rec.CurrentSnapshotID, rec.SnapshottedAt, oldAt)
	}
}
