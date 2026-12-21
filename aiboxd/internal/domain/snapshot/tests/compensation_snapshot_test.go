package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/adapters/outbound/fake/tests/support"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// TestSnapshotCancelledRequestContextStillCaptures: the capture copies the
// preserved disk. A client that hangs up mid-capture must not abandon it and
// leave the sandbox Snapshotting with the disk neither captured nor settled.
//
// Same trigger as the stop's: the request is cancelled from inside the snapshot,
// by the network's Detach, and the capture steps that follow run on teardown(ctx).
func TestSnapshotCancelledRequestContextStillCaptures(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	netw := &support.CancellingNetwork{Network: h.network, OnCall: "network.Detach"}
	d := h.deps()
	d.Network = netw
	uc := snapshot.NewSnapshotService(d, repoWith(sb))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	netw.Arm(cancel)

	res, err := uc.SnapshotSession(ctx, snapshotCommand(sb.CurrentSessionID()))
	if !netw.Fired() {
		t.Fatal("the test never cancelled the request mid-capture: the assertion would be vacuous")
	}
	if err != nil {
		t.Fatalf("SnapshotSession = %v, want the capture to complete on teardown(ctx)", err)
	}
	if res.Snapshot.ID == "" {
		t.Fatal("no snapshot was captured")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a cancelled snapshot", got)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
}

// TestSnapshotDetachSuccessClearsTheAttachment: a capture that detached the
// network must not leave the stopped sandbox naming a namespace that is gone.
func TestSnapshotDetachSuccessClearsTheAttachment(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	uc := h.newSnapshotter(repoWith(sb))

	if _, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID())); err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	if att := sb.Attachment(); att != nil && att.NetworkID() != "" {
		t.Fatalf("a stopped sandbox still names netns %q, which the detach destroyed", att.NetworkID())
	}
}

// TestSnapshotDetachFailureKeepsTheAttachment: the failed half of the same rule.
func TestSnapshotDetachFailureKeepsTheAttachment(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.network.FailDetach(errors.New("netns busy"))
	uc := h.newSnapshotter(repoWith(sb))

	if _, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID())); err == nil {
		t.Fatal("SnapshotSession = nil, want the detach failure")
	}
	if att := sb.Attachment(); att == nil || att.NetworkID() == "" {
		t.Fatal("the attachment was cleared although the detach failed")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a detach failure: the VMM is dead and the disk is resumable", got)
	}
}
