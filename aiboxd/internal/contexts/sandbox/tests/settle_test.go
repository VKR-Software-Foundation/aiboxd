package tests

import (
	"testing"
	"time"

	"aiboxd/internal/contexts/sandbox"
)

// The three transitions that also SET fields must apply the state and the fields
// in ONE critical section. A caller that made two calls (Advance, then a setter)
// left a window in which a reader saw the new state with the previous boot's —
// or previous stop's — bookkeeping. These tests pin the atomic forms directly;
// the app tests that drove the split calls are the regression they exist for.

// resumeReady walks a sandbox to the state a resume leaves it in just before the
// finish: Stopped, preserved, carrying the snapshot bookkeeping a stop records.
func resumeReady(t *testing.T) (*sandbox.Sandbox, string) {
	t.Helper()
	sb := newTestSandbox(t)
	// A stop reason describes a stop, and the preserved disk it left.
	moveTo(t, sb, sandbox.StateReady)
	if err := sb.Advance(sandbox.StateStopping); err != nil {
		t.Fatalf("Ready → Stopping: %v", err)
	}
	if err := sb.SetWritablePreserved(true); err != nil {
		t.Fatalf("SetWritablePreserved: %v", err)
	}
	const snapID = "snap-captured"
	if err := sb.SetCurrentSnapshot(snapID); err != nil {
		t.Fatalf("SetCurrentSnapshot: %v", err)
	}
	if err := sb.SetSnapshottedAt(mustTime(t)); err != nil {
		t.Fatalf("SetSnapshottedAt: %v", err)
	}
	if err := sb.SetStopReason(sandbox.StopReasonSnapshot); err != nil {
		t.Fatalf("SetStopReason: %v", err)
	}
	if err := sb.Advance(sandbox.StateStopped); err != nil {
		t.Fatalf("Stopping → Stopped: %v", err)
	}
	return sb, snapID
}

// TestSettleResumeAppliesStateAndFieldsTogether: Booting → Ready must carry
// writablePreserved=false, no snapshot, no capture time and no stop reason IN THE
// SAME critical section as the transition.
func TestSettleResumeAppliesStateAndFieldsTogether(t *testing.T) {
	sb, _ := resumeReady(t)
	// NewSession is the resume's FIRST step: it claims the epoch and moves
	// Stopped → Booting in one critical section.
	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if sb.State() != sandbox.StateBooting {
		t.Fatalf("state after NewSession = %v, want Booting", sb.State())
	}

	if err := sb.SettleResume(); err != nil {
		t.Fatalf("SettleResume: %v", err)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
	if sb.WritablePreserved() {
		t.Fatal("WritablePreserved = true after a resume: the disk is no longer parked")
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q after a resume, want empty: the disk has diverged", got)
	}
	if got := sb.SnapshottedAt(); !got.IsZero() {
		t.Fatalf("SnapshottedAt = %v after a resume, want zero", got)
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q after a resume, want empty: the sandbox is running", got)
	}

	// An illegal move applies NOTHING: a second SettleResume on a Ready sandbox
	// is refused and leaves the aggregate as it was.
	if err := sb.SettleResume(); err == nil {
		t.Fatal("second SettleResume = nil error, want ErrInvalidTransition")
	}
}

// TestSettleStopAppliesStateAndFieldsTogether: Snapshotting → Stopped with the
// new snapshot, its capture time and the stop reason, atomically.
func TestSettleStopAppliesStateAndFieldsTogether(t *testing.T) {
	sb := newTestSandbox(t)
	moveTo(t, sb, sandbox.StateReady)
	if err := sb.Advance(sandbox.StateSnapshotting); err != nil {
		t.Fatalf("Ready → Snapshotting: %v", err)
	}
	at := mustTime(t)

	if err := sb.SettleStop("snap-new", at, sandbox.StopReasonSnapshot, true); err != nil {
		t.Fatalf("SettleStop: %v", err)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved = false, want true: the disk was preserved")
	}
	if got := sb.CurrentSnapshotID(); got != "snap-new" {
		t.Fatalf("CurrentSnapshotID = %q, want snap-new", got)
	}
	if got := sb.SnapshottedAt(); !got.Equal(at) {
		t.Fatalf("SnapshottedAt = %v, want %v", got, at)
	}
	if got := sb.StopReason(); got != sandbox.StopReasonSnapshot {
		t.Fatalf("StopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
	}

	// A refused transition applies nothing — including the fields. A caller that
	// failed to capture must not be told it did.
	other := newTestSandbox(t)
	moveTo(t, other, sandbox.StateReady)
	if err := other.SettleStop("snap-nope", at, sandbox.StopReasonSnapshot, true); err == nil {
		t.Fatal("SettleStop from Ready = nil error, want ErrInvalidTransition")
	}
	if other.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready left alone", other.State())
	}
	if got := other.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q after a refused settle, want empty", got)
	}

	// An invalid snapshot id is refused BEFORE the transition, so a caller
	// cannot stop a sandbox onto a reference the domain would not store.
	third := newTestSandbox(t)
	moveTo(t, third, sandbox.StateReady)
	if err := third.Advance(sandbox.StateSnapshotting); err != nil {
		t.Fatal(err)
	}
	if err := third.SettleStop("../escape", at, sandbox.StopReasonSnapshot, true); err == nil {
		t.Fatal("SettleStop(traversal id) = nil error, want sandbox.ErrInvalidSnapshotID")
	}
	if third.State() != sandbox.StateSnapshotting {
		t.Fatalf("state = %v after a refused id, want Snapshotting untouched", third.State())
	}
}

// TestSettleStopWithoutCaptureClearsTheStopReason: the failed-CAPTURE rule — the
// stop happened, the copy did not, so the sandbox is Stopped and preserved with
// no stop reason and no snapshot.
func TestSettleStopWithoutCaptureClearsTheStopReason(t *testing.T) {
	sb := newTestSandbox(t)
	moveTo(t, sb, sandbox.StateReady)
	if err := sb.Advance(sandbox.StateSnapshotting); err != nil {
		t.Fatal(err)
	}

	if err := sb.SettleStop("", time.Time{}, "", true); err != nil {
		t.Fatalf("SettleStop: %v", err)
	}
	if sb.State() != sandbox.StateStopped || !sb.WritablePreserved() {
		t.Fatalf("state = %v preserved = %v, want Stopped and preserved", sb.State(), sb.WritablePreserved())
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty", got)
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q, want empty: nothing was captured", got)
	}
}

// TestForgetSnapshotClearsTheSnapshotStopReason: deleting a snapshot clears the
// reference AND the reason it happened, in one critical section — otherwise a
// session renders stopReason "snapshot" with no snapshot id.
func TestForgetSnapshotClearsTheSnapshotStopReason(t *testing.T) {
	sb, snapID := resumeReady(t)
	_ = snapID

	if err := sb.ForgetSnapshot(); err != nil {
		t.Fatalf("ForgetSnapshot: %v", err)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty", got)
	}
	if got := sb.SnapshottedAt(); !got.IsZero() {
		t.Fatalf("SnapshottedAt = %v, want zero", got)
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("StopReason = %q, want empty: the snapshot it named is gone", got)
	}
	// The disk is untouched: deleting a snapshot breaks no resume.
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved = false: the sandbox must stay resumable")
	}

	// A stop reason that is NOT about a snapshot is not this method's business.
	other := newTestSandbox(t)
	moveTo(t, other, sandbox.StateFailed)
	if err := other.SetStopReason("drained"); err != nil {
		t.Fatalf("SetStopReason: %v", err)
	}
	if err := other.ForgetSnapshot(); err != nil {
		t.Fatalf("ForgetSnapshot: %v", err)
	}
	if got := other.StopReason(); got != "drained" {
		t.Fatalf("StopReason = %q, want the unrelated reason left alone", got)
	}
}

// TestClearNetworkKeepsTheAddress: what a STOP applies. The namespace and the TAP
// are the parts a detach destroyed; the guest address outlives them, because a
// stopped and resumable sandbox still has one and the CLI renders its record from
// it (`sandbox stop -json`). Dropping the whole value made that record report no
// IP at all.
func TestClearNetworkKeepsTheAddress(t *testing.T) {
	sb := newTestSandbox(t)
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "net-1", TAP: "tap1", IP: "10.0.0.2", PrefixLen: 24,
		MAC: "aa:fc:00:00:00:01", HostPeer: "vh-net-1", HostPeerIP: "10.0.1.2",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	// Clearing the handles is a teardown step: it is legal once the stop began.
	moveTo(t, sb, sandbox.StateStopping)

	if err := sb.ClearNetwork(); err != nil {
		t.Fatalf("ClearNetwork: %v", err)
	}
	got := sb.Attachment()
	if got == nil {
		t.Fatal("sandbox.Attachment = nil after ClearNetwork, want the address retained")
	}
	if got.NetworkID() != "" || got.TAP() != "" {
		t.Fatalf("sandbox.Attachment = %+v, want the namespace and TAP cleared: both were detached", got)
	}
	if got.IP() != "10.0.0.2" || got.PrefixLen() != 24 || got.MAC() != "aa:fc:00:00:00:01" {
		t.Fatalf("sandbox.Attachment = %+v, want the address, prefix and MAC untouched", got)
	}
	if got.HostPeer() != "vh-net-1" || got.HostPeerIP() != "10.0.1.2" {
		t.Fatalf("sandbox.Attachment = %+v, want the host peer pair untouched", got)
	}

	// No attachment is a no-op, not a panic or an invented one.
	pending := newTestSandbox(t)
	moveTo(t, pending, sandbox.StateStopping)
	if err := pending.ClearNetwork(); err != nil {
		t.Fatalf("ClearNetwork on a sandbox that never attached: %v", err)
	}
	if pending.Attachment() != nil {
		t.Fatalf("sandbox.Attachment = %+v on a sandbox that never attached", pending.Attachment())
	}

	// And the cleared value is what a Detach of a stopped sandbox would find:
	// nothing to delete, which the network adapter treats as a no-op.
	if att := sb.Attachment(); att != nil && att.NetworkID() != "" {
		t.Fatalf("a stopped sandbox still names the netns %q", att.NetworkID())
	}
}
