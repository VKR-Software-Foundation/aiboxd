package tests

import (
	"context"
	"testing"
	"time"

	"aiboxd/internal/domain/snapshot"
)

// TestCreateFromSnapshotRecordsSourceIdAndCaptureTimeTogether: attestSource
// records the id and the capture time from the ONE registry read as a pair, so
// the stored sandbox's Record reports both — never an id with a zero time.
func TestCreateFromSnapshotRecordsSourceIdAndCaptureTimeTogether(t *testing.T) {
	h := newHarness()
	h.registry = snapshot.NewSnapshotRegistry()
	uc := snapshot.NewCreateSandbox(h.deps())
	at := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	snap := h.seedSnapshot(t, snapshot.Snapshot{
		ID:        "snap-source",
		Image:     "alpine:3.20",
		CreatedAt: at,
	})

	sb, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand(snap.ID))
	if err != nil {
		t.Fatalf("CreateSandbox from snapshot: %v", err)
	}
	rec := sb.Record()
	if rec.CurrentSnapshotID != snap.ID {
		t.Fatalf("Record.CurrentSnapshotID = %q, want %q", rec.CurrentSnapshotID, snap.ID)
	}
	if !rec.SnapshottedAt.Equal(at) {
		t.Fatalf("Record.SnapshottedAt = %v, want %v", rec.SnapshottedAt, at)
	}
}
