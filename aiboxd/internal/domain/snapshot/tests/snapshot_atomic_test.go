package tests

import (
	"context"
	"errors"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
)

// A STOP or RESUME that reaches its terminal state must land there WITH its
// bookkeeping, in one critical section. The defect: the state moved first and
// the fields followed as separate locked calls, so a concurrent GET or list
// could render
//
//   - a Stopped sandbox with no snapshot, no stop reason and no preserved disk,
//   - a Ready sandbox still carrying the previous boot's snapshotId, stopReason,
//     snapshottedAt and writablePreserved.
//
// These tests assert the invariant on every crossing, by reading the aggregate
// from a watcher that fails as soon as it sees a state with impossible fields.
// The window is small, so the watcher runs on a goroutine pool with the doors
// held open by the store seams; a single read after the call would not see it.

// watchInvariants polls sb and reports the first violation through errs. It stops
// when done is closed.
//
// Each observation is ONE Record(), not a State() followed by four accessors.
// Every accessor takes its own RLock, so five calls are five critical sections and
// a writer can land between any two of them: State() answers Ready, the writer
// completes SettleStop, and the bookkeeping reads that follow report the STOPPED
// sandbox's facts — a combination no instant of the aggregate ever held. Reading
// them separately reported the watcher's own torn view as a production defect
// (it failed only under load, when the writer hit the gap). Record() reads all the
// fields under one lock, which is the shape a handler actually uses.
func watchInvariants(done <-chan struct{}, sb *sandbox.Sandbox) <-chan string {
	bad := make(chan string, 16)
	go func() {
		defer close(bad)
		for {
			select {
			case <-done:
				return
			default:
			}
			rec := sb.Record()
			switch rec.State {
			case sandbox.StateStopped:
				// A stopped sandbox may legitimately have no snapshot (a plain
				// stop), but it must not have a capture time or a reason without
				// one: those describe a capture that did not happen.
				if rec.CurrentSnapshotID == "" && (!rec.SnapshottedAt.IsZero() || rec.StopReason != "") {
					bad <- "Stopped with no snapshot but a capture time or stop reason"
					return
				}
			case sandbox.StateReady:
				if rec.WritablePreserved || rec.CurrentSnapshotID != "" ||
					!rec.SnapshottedAt.IsZero() || rec.StopReason != "" {
					bad <- "Ready with bookkeeping that only a parked stop has"
					return
				}
			}
		}
	}()
	return bad
}

// TestSnapshotCompletionIsOneAtomicUpdate: after SnapshotSession returns, and
// throughout, a Stopped sandbox from a capture carries ALL of its facts —
// snapshot id, capture time, stop reason "snapshot", preserved disk.
func TestSnapshotCompletionIsOneAtomicUpdate(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	done := make(chan struct{})
	bad := watchInvariants(done, sb)
	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	close(done)
	for msg := range bad {
		t.Fatalf("a reader observed %s", msg)
	}
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}

	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	if got := sb.CurrentSnapshotID(); got != res.Snapshot.ID {
		t.Fatalf("CurrentSnapshotID = %q, want %q", got, res.Snapshot.ID)
	}
	if got := sb.StopReason(); got != sandbox.StopReasonSnapshot {
		t.Fatalf("StopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved = false: a captured stop leaves the sandbox resumable")
	}
	if sb.SnapshottedAt().IsZero() {
		t.Fatal("SnapshottedAt is zero after a capture")
	}
	// And the record is in the registry, not merely on the aggregate.
	if _, err := uc.GetSnapshot(context.Background(), res.Snapshot.ID); err != nil {
		t.Fatalf("the snapshot the sandbox names is not in the registry: %v", err)
	}
}

// TestSnapshotCreateFailureLeavesStoppedWithNoReason: the failed CAPTURE keeps the
// sandbox Stopped and RESUMABLE, with the reason of the previous stop cleared —
// nothing was captured, so no reason describes it, and no capture time survives
// to describe a snapshot that was never made.
func TestSnapshotCreateFailureLeavesStoppedWithNoReason(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	sb.SetStopReason("previous")
	if err := sb.SetCurrentSnapshot("snap-previous"); err != nil {
		t.Fatalf("setup: %v", err)
	}
	sb.SetSnapshottedAt(time.Now().UTC())
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)
	h.snapshots.CreateErr = errors.New("disk full")

	if _, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID())); err == nil {
		t.Fatal("SnapshotSession with a failing Create = nil error")
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved = false: the preserved disk is what makes a retry possible")
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q, want empty: the previous stop's reason is not this stop's", got)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty: nothing was captured", got)
	}
	if !sb.SnapshottedAt().IsZero() {
		t.Fatalf("SnapshottedAt = %v, want zero: no capture happened", sb.SnapshottedAt())
	}
	// Resumable, which is the promise the 500 is hiding behind.
	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume after a failed capture: %v", err)
	}
}

// TestResumeCompletionIsOneAtomicUpdate: a resume that reaches Ready carries
// none of the stopped sandbox's bookkeeping, and never does at any instant.
func TestResumeCompletionIsOneAtomicUpdate(t *testing.T) {
	h := newHarness()
	sb, _ := h.stoppedSandbox(t)
	if err := sb.SetCurrentSnapshot("snap-captured"); err != nil {
		t.Fatalf("setup: %v", err)
	}
	sb.SetSnapshottedAt(time.Now().UTC())
	sb.SetStopReason(sandbox.StopReasonSnapshot)

	done := make(chan struct{})
	bad := watchInvariants(done, sb)
	res, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb))
	close(done)
	for msg := range bad {
		t.Fatalf("a reader observed %s", msg)
	}
	if err != nil {
		t.Fatalf("ResumeSandbox: %v", err)
	}
	if !res.Resumed || sb.State() != sandbox.StateReady {
		t.Fatalf("resumed = %v state = %v, want true and Ready", res.Resumed, sb.State())
	}
	if sb.WritablePreserved() || sb.CurrentSnapshotID() != "" ||
		!sb.SnapshottedAt().IsZero() || sb.StopReason() != "" {
		t.Fatalf("Ready sandbox still carries %q/%v/%v: the resume did not clear the stopped "+
			"bookkeeping with the transition", sb.CurrentSnapshotID(), sb.SnapshottedAt(), sb.StopReason())
	}
}

// TestDeleteSnapshotClearsTheSnapshotStopReason: a deleted snapshot must not
// leave the session rendering stopReason "snapshot" (with a stoppedAt) and no
// snapshot id — a capture that no longer exists. The sandbox stays resumable.
func TestDeleteSnapshotClearsTheSnapshotStopReason(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	if got := sb.StopReason(); got != sandbox.StopReasonSnapshot {
		t.Fatalf("setup: StopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
	}

	done := make(chan struct{})
	bad := watchInvariants(done, sb)
	if _, err := uc.DeleteSnapshot(context.Background(), res.Snapshot.ID); err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	close(done)
	for msg := range bad {
		t.Fatalf("a reader observed %s", msg)
	}

	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty", got)
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q after the snapshot was deleted, want empty: a session would "+
			"render stopReason without a snapshot id", got)
	}
	if !sb.SnapshottedAt().IsZero() {
		t.Fatalf("SnapshottedAt = %v, want zero", sb.SnapshottedAt())
	}
	// The sandbox's OWN preserved disk is untouched, so it still resumes.
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved = false: deleting a snapshot must not strand the sandbox")
	}
	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume after the snapshot delete: %v", err)
	}
}

// TestStopClearsADetachedAttachment: a stopped sandbox no longer reports the
// NAMESPACE its stop detached — that name is the one that stops existing, which
// is the defect (the no-op left it served).
//
// The address is deliberately KEPT: `sandbox stop -json` renders its record from
// the attachment (sandboxverbs/render.RecordOf), and drop-without-replacement
// would make a sandbox that DOES resume report no address at all. Resume replaces
// the whole attachment on its next Attach, so the address is the only part that is
// still true for a stopped, resumable sandbox.
func TestStopClearsADetachedAttachment(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	before := sb.Attachment()
	if before == nil {
		t.Fatal("setup: the create recorded no attachment")
	}
	if before.NetworkID() == "" || before.IP() == "" || before.TAP() == "" {
		t.Fatalf("setup: attachment = %+v, want a namespace, a TAP and an address", before)
	}
	if err := sandbox.NewStopSandbox(h.lifecycleDeps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	got := sb.Attachment()
	if got != nil && (got.NetworkID() != "" || got.TAP() != "") {
		t.Fatalf("sandbox.Attachment = %+v after a stop, want no namespace and no TAP: both were detached", got)
	}
	if got == nil || got.IP() != before.IP() {
		t.Fatalf("sandbox.Attachment = %+v after a stop, want the address %q retained for the record",
			got, before.IP())
	}
	// And the detach ran exactly once for the attachment that was stored.
	if n := len(h.network.Detached()); n != 1 {
		t.Fatalf("Detach calls = %d, want 1", n)
	}
}
