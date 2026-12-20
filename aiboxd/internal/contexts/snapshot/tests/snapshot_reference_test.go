package tests

import (
	"context"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// currentSnapshotId describes a disk. The moment the disk DIVERGES from what was
// captured, the id stops being true, and a client reading it would be told about a
// snapshot that is not its disk:
//
//   - a plain STOP preserves a disk the sandbox has written to since the capture,
//   - a RESUME boots a fresh VM and re-provisions the guest, so the disk is
//     regenerated.
//
// Both clear currentSnapshotId and snapshottedAt. The SNAPSHOT ITSELF is never
// touched by either: it is immutable and remains restorable, and deleting it is a
// separate operation.

// snapshotThenStop takes a snapshot and then performs a plain stop of the resumed
// sandbox, so the disk changes after the capture.
func TestPlainStopClearsSnapshotReference(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)

	res, err := h.newSnapshotter(repo).SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	snapshotID := res.Snapshot.ID
	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume: %v", err)
	}
	// The resume ALREADY cleared it; re-establish the reference so this test is
	// about the stop and not about the resume. A create-from-snapshot records
	// the source, which is the shape a client sees.
	if err := sb.SetCurrentSnapshot(snapshotID); err != nil {
		t.Fatalf("SetCurrentSnapshot: %v", err)
	}

	if err := sandbox.NewStopSandbox(h.lifecycleDeps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q after a plain stop, want empty: the preserved disk is not "+
			"the snapshot's content any more", got)
	}
	if !sb.SnapshottedAt().IsZero() {
		t.Fatalf("SnapshottedAt = %v after a plain stop, want zero", sb.SnapshottedAt())
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q after a plain stop, want empty", got)
	}
	// The snapshot record and its disk are gone nowhere.
	if _, err := h.newSnapshotter(repo).GetSnapshot(context.Background(), snapshotID); err != nil {
		t.Fatalf("the snapshot record was removed by a plain stop: %v", err)
	}
}

// TestResumeClearsSnapshotReference: a resume regenerates the disk, so the id of
// what it was captured as describes neither the disk nor the boot.
func TestResumeClearsSnapshotReference(t *testing.T) {
	h := newHarness()
	sb, _ := h.stoppedSandbox(t)
	if err := sb.SetCurrentSnapshot("snap-captured"); err != nil {
		t.Fatalf("SetCurrentSnapshot: %v", err)
	}
	sb.SetStopReason(sandbox.StopReasonSnapshot)

	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q after a resume, want empty", got)
	}
	if !sb.SnapshottedAt().IsZero() {
		t.Fatalf("SnapshottedAt = %v after a resume, want zero", sb.SnapshottedAt())
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q after a resume, want empty: the sandbox is running", got)
	}
}
