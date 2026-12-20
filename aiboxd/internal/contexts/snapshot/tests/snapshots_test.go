package tests

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/contexts/snapshot"
)

// Explicit snapshots: a running sandbox is stopped AND its preserved disk copied
// out as an immutable snapshot a client can name, list, delete and create new
// sandboxes from.
//
// The rules these tests pin, in order:
//
//   - the VM is stopped BEFORE the disk is copied: a capture of a disk a VMM is
//     still writing is not a snapshot,
//   - a capture that fails leaves the sandbox STOPPED and RESUMABLE, never
//     Failed and never diskless,
//   - a stop that was never going to work (Stopped, Stopping, Snapshotting,
//     Failed) is refused with the sentinel the HTTP layer maps, before any side
//     effect,
//   - deleting a snapshot clears every sandbox's reference to it and does NOT
//     break a resume of the sandbox's own preserved disk,
//   - create-from-snapshot restores THAT snapshot's disk and re-provisions the
//     guest with Resume.

// newSnapshotter wires the service over the harness's ports.
func (h *harness) newSnapshotter(repo *sandbox.Repo) *snapshot.SnapshotService {
	return snapshot.NewSnapshotService(h.deps(), repo)
}

// snapshotCommand is a valid snapshot request for sessionID.
func snapshotCommand(sessionID string) snapshot.SnapshotCommand {
	return snapshot.SnapshotCommand{SessionID: sessionID}
}

// TestSnapshotSessionStopsVMThenCreatesSnapshot is the whole happy path.
func TestSnapshotSessionStopsVMThenCreatesSnapshot(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)
	h.rec.Reset()

	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}

	// ORDER: flush, kill, detach, preserve, then copy. A capture before the kill
	// would snapshot a disk the VMM is still writing.
	wantOrder := []string{
		"agent.Sync",
		"runtime.Stop",
		"network.Detach",
		"artifact.Preserve",
		"snapshot.Create",
	}
	if got := h.calls(); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("call order = %v, want %v", got, wantOrder)
	}

	// The sandbox is STOPPED with its disk preserved, and it says WHY.
	if res.Sandbox != sb {
		t.Fatalf("res.Sandbox = %v, want the aggregate that was addressed", res.Sandbox)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false: a snapshot stop must leave the sandbox resumable")
	}
	if got := sb.StopReason(); got != sandbox.StopReasonSnapshot {
		t.Fatalf("StopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
	}
	if sb.MachineRef() != 0 {
		t.Fatalf("machine ref = %v, want 0: the VM is dead and its handle dropped", sb.MachineRef())
	}

	// The snapshot record the client reads.
	snap := res.Snapshot
	if snap.ID == "" {
		t.Fatal("Snapshot.ID is empty")
	}
	if snap.Status != snapshot.SnapshotStatusCreated {
		t.Fatalf("Snapshot.Status = %q, want %q", snap.Status, snapshot.SnapshotStatusCreated)
	}
	if snap.SourceSessionID != sb.CurrentSessionID() {
		t.Fatalf("Snapshot.SourceSessionID = %q, want %q", snap.SourceSessionID, sb.CurrentSessionID())
	}
	if snap.SourceSandboxID != sb.ID() {
		t.Fatalf("Snapshot.SourceSandboxID = %q, want %q", snap.SourceSandboxID, sb.ID())
	}
	if snap.SizeBytes <= 0 {
		t.Fatalf("Snapshot.SizeBytes = %d, want the store's size", snap.SizeBytes)
	}
	if snap.Image != sb.Image().String() {
		t.Fatalf("Snapshot.Image = %q, want %q", snap.Image, sb.Image().String())
	}
	if snap.CreatedAt.IsZero() || snap.UpdatedAt.IsZero() {
		t.Fatalf("timestamps = %v / %v, want both set", snap.CreatedAt, snap.UpdatedAt)
	}
	if !snap.ExpiresAt.IsZero() {
		t.Fatalf("ExpiresAt = %v, want zero for a request with no expiration", snap.ExpiresAt)
	}
	if got := sb.CurrentSnapshotID(); got != snap.ID {
		t.Fatalf("CurrentSnapshotID = %q, want the new snapshot %q", got, snap.ID)
	}
	if sb.SnapshottedAt().IsZero() {
		t.Fatal("SnapshottedAt is zero after a snapshot")
	}

	// The store was asked to capture THIS sandbox under THIS snapshot id, and
	// the manifest carries what the service knows.
	created := h.snapshots.Created()
	if len(created) != 1 || created[0].SnapshotID != snap.ID || created[0].SandboxID != sb.ID() {
		t.Fatalf("snapshot Create calls = %+v, want one for (%s, %s)", created, snap.ID, sb.ID())
	}
	var meta snapshot.SnapshotMetadata
	if err := json.Unmarshal(h.snapshots.SnapshotMeta(snap.ID), &meta); err != nil {
		t.Fatalf("the manifest the store holds is not the metadata JSON: %v", err)
	}
	if meta.ID != snap.ID || meta.SourceSessionID != snap.SourceSessionID || meta.Image != snap.Image {
		t.Fatalf("manifest = %+v, want it to describe the snapshot %+v", meta, snap)
	}

	// And it is in the registry, listable, and fetchable.
	got, err := uc.GetSnapshot(context.Background(), snap.ID)
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	if got.ID != snap.ID {
		t.Fatalf("GetSnapshot ID = %q, want %q", got.ID, snap.ID)
	}
	all, err := uc.ListSnapshots(context.Background())
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(all) != 1 || all[0].ID != snap.ID {
		t.Fatalf("ListSnapshots = %+v, want exactly the new snapshot", all)
	}
}

// TestSnapshotSessionExpirationSetsExpiresAt: the request's expiration is
// milliseconds, and it becomes an absolute time.
func TestSnapshotSessionExpirationSetsExpiresAt(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	uc := h.newSnapshotter(repoWith(sb))

	const expiryMS int64 = 3_600_000
	before := time.Now()
	res, err := uc.SnapshotSession(context.Background(),
		snapshot.SnapshotCommand{SessionID: sb.CurrentSessionID(), Expiration: expiryMS})
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	want := before.Add(time.Duration(expiryMS) * time.Millisecond)
	if d := res.Snapshot.ExpiresAt.Sub(want); d < -2*time.Second || d > 2*time.Second {
		t.Fatalf("ExpiresAt = %v, want about %v", res.Snapshot.ExpiresAt, want)
	}
	if h.snapshots.SnapshotMeta(res.Snapshot.ID) == nil {
		t.Fatal("manifest not written")
	}
}

// TestSnapshotSessionCreateFailureLeavesSandboxStoppedResumable is the failure
// rule that keeps a client's data: the disk was preserved, the COPY failed, so
// the sandbox is a stopped sandbox whose disk is intact — not a Failed one.
func TestSnapshotSessionCreateFailureLeavesSandboxStoppedResumable(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)
	boom := errors.New("disk full")
	h.snapshots.CreateErr = boom

	_, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the store's Create failure", err)
	}

	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped: a failed CAPTURE is not a failed stop", sb.State())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false: the disk the capture failed to copy must stay resumable")
	}
	if sb.CurrentSnapshotID() != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty: no snapshot was made", sb.CurrentSnapshotID())
	}
	if sb.StopReason() != "" {
		t.Fatalf("StopReason = %q, want empty: the stop did not capture anything", sb.StopReason())
	}
	// The preserved disk was not discarded on the way out.
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard called %d times, want 0: the snapshot stop must never remove the preserved disk", len(got))
	}
	// And no record was left that a client could name.
	if _, err := uc.GetSnapshot(context.Background(), "snap-1"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("GetSnapshot after a failed create = %v, want snapshot.ErrSnapshotNotFound", err)
	}

	// The sandbox really is resumable: the preserved disk is what makes that true.
	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume after a failed snapshot capture: %v", err)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state after resume = %v, want Ready", sb.State())
	}
}

// TestSnapshotSessionRuntimeStopFailureMarksFailedNoSnapshot: if the VM cannot be
// stopped the disk may still be written to, so nothing is captured and nothing is
// discarded — the same rule the stop path states.
func TestSnapshotSessionRuntimeStopFailureMarksFailedNoSnapshot(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	uc := h.newSnapshotter(repoWith(sb))
	h.runtime.FailStop(errors.New("vmm survived"))

	_, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err == nil {
		t.Fatal("SnapshotSession with a surviving VMM = nil error")
	}
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("err = %v, want sandbox.ErrProcessSurvived", err)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
	if len(h.snapshots.Created()) != 0 {
		t.Fatal("a snapshot was captured although the VMM survived")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard called %d times: a disk a live VMM may write must be left alone", len(got))
	}
}

// TestSnapshotSessionOnStoppedIs410: a stop that already happened is the resume
// signal, and a snapshot cannot be taken of a sandbox that is not running.
func TestSnapshotSessionOnStoppedIs410(t *testing.T) {
	h := newHarness()
	sb, repo := h.stoppedSandbox(t)
	uc := h.newSnapshotter(repo)
	h.rec.Reset()

	_, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if !errors.Is(err, sandbox.ErrSandboxStopped) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxStopped", err)
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("calls = %v, want none: a refusal has no side effect", got)
	}
}

// TestSnapshotSessionOnStoppingIs422: the two transient states answer their own
// sentinels, because a client retries differently on each.
func TestSnapshotSessionOnStoppingIs422(t *testing.T) {
	cases := []struct {
		state sandbox.State
		want  error
	}{
		{sandbox.StateStopping, sandbox.ErrSandboxStopping},
		{sandbox.StateSnapshotting, sandbox.ErrSandboxSnapshotting},
	}
	for _, tc := range cases {
		t.Run(tc.state.String(), func(t *testing.T) {
			h := newHarness()
			sb := h.readySandbox(t)
			uc := h.newSnapshotter(repoWith(sb))
			moveState(t, sb, tc.state)
			h.rec.Reset()
			_, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("calls = %v, want none: a refusal has no side effect", got)
			}
			if sb.State() != tc.state {
				t.Fatalf("state = %v, want it left %v", sb.State(), tc.state)
			}
		})
	}
}

// TestSnapshotSessionOnFailedAndIdleRefusals completes the state table. Pending
// and Booting are aggregates that never reached Ready, so they are built in that
// state rather than walked to it — Create walks through both.
func TestSnapshotSessionOnFailedAndIdleRefusals(t *testing.T) {
	cases := []struct {
		state sandbox.State
		want  error
	}{
		{sandbox.StateFailed, sandbox.ErrSandboxNotResumable},
		{sandbox.StatePending, sandbox.ErrNotReady},
		{sandbox.StateBooting, sandbox.ErrNotReady},
	}
	for _, tc := range cases {
		t.Run(tc.state.String(), func(t *testing.T) {
			h := newHarness()
			sb := sandboxIn(t, tc.state)
			uc := h.newSnapshotter(repoWith(sb))
			h.rec.Reset()
			_, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("calls = %v, want none: a refusal has no side effect", got)
			}
		})
	}
}

// TestSnapshotSessionUnknownAndMalformedSessionIs404: a session id names a
// sandbox; one that does not parse or does not exist is the named 404, before any
// side effect.
func TestSnapshotSessionUnknownAndMalformedSessionIs404(t *testing.T) {
	h := newHarness()
	uc := h.newSnapshotter(sandbox.NewRepo())

	for _, id := range []string{"not-a-session", "", "sess_never-created", "sess_../x_1"} {
		if _, err := uc.SnapshotSession(context.Background(), snapshot.SnapshotCommand{SessionID: id}); !errors.Is(err, sandbox.ErrSandboxNotFound) {
			t.Errorf("SnapshotSession(%q) = %v, want sandbox.ErrSandboxNotFound", id, err)
		}
	}
}

// TestSnapshotSessionStaleEpochIs410: a session id from an ended boot is the
// resume signal and must not snapshot the boot that replaced it.
func TestSnapshotSessionStaleEpochIs410(t *testing.T) {
	h := newHarness()
	sb, repo := h.stoppedSandbox(t)
	stale := sb.CurrentSessionID()
	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume: %v", err)
	}

	_, err := h.newSnapshotter(repo).SnapshotSession(context.Background(), snapshotCommand(stale))
	if !errors.Is(err, sandbox.ErrSandboxStopped) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxStopped for a stale session id", err)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want the running boot left Ready", sb.State())
	}
}

// TestDeleteSnapshotClearsReferenceAndResumeStillWorks: deleting an explicit
// snapshot must clear the sandbox's reference to it (the disk a client is told
// about is gone) and must NOT touch the sandbox's OWN preserved disk, so the
// sandbox still resumes.
func TestDeleteSnapshotClearsReferenceAndResumeStillWorks(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	snapshotID := res.Snapshot.ID
	if sb.CurrentSnapshotID() != snapshotID {
		t.Fatalf("setup: CurrentSnapshotID = %q, want %q", sb.CurrentSnapshotID(), snapshotID)
	}
	// The snapshot store must know about it, so a restore WOULD have worked.
	if !h.snapshots.HasSnapshot(snapshotID) {
		t.Fatal("setup: the store does not hold the snapshot")
	}

	deleted, err := uc.DeleteSnapshot(context.Background(), snapshotID)
	if err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	if deleted.ID != snapshotID {
		t.Fatalf("DeleteSnapshot returned %q, want %q", deleted.ID, snapshotID)
	}
	if deleted.Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("deleted Status = %q, want %q", deleted.Status, snapshot.SnapshotStatusDeleted)
	}
	if h.snapshots.HasSnapshot(snapshotID) {
		t.Fatal("the store still holds the snapshot after Delete")
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, []string{snapshotID}) {
		t.Fatalf("store Delete calls = %v, want [%s]", got, snapshotID)
	}

	// The reference is cleared: a client is never told about a snapshot that no
	// longer exists.
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q, want empty after the snapshot was deleted", got)
	}
	if !sb.SnapshottedAt().IsZero() {
		t.Fatalf("SnapshottedAt = %v, want zero after the snapshot was deleted", sb.SnapshottedAt())
	}

	// A deleted snapshot is not found: by id or by list.
	if _, err := uc.GetSnapshot(context.Background(), snapshotID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("GetSnapshot(deleted) = %v, want snapshot.ErrSnapshotNotFound", err)
	}
	if all, _ := uc.ListSnapshots(context.Background()); len(all) != 0 {
		t.Fatalf("ListSnapshots = %+v, want none", all)
	}

	// And the SANDBOX still resumes: the delete removed the snapshot's copy, not
	// the sandbox's own preserved disk.
	if _, err := h.resumer().ResumeSandbox(context.Background(), h.resumeCommand(sb)); err != nil {
		t.Fatalf("resume after deleting the explicit snapshot: %v", err)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state after resume = %v, want Ready", sb.State())
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Errorf("Discard called %v: a snapshot delete must never remove a sandbox directory", got)
	}
}

// TestDeleteSnapshotTwiceIs410: the second delete names a snapshot that is gone.
func TestDeleteSnapshotTwiceIs410(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	uc := h.newSnapshotter(repoWith(sb))
	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	if _, err := uc.DeleteSnapshot(context.Background(), res.Snapshot.ID); err != nil {
		t.Fatalf("first DeleteSnapshot: %v", err)
	}
	if _, err := uc.DeleteSnapshot(context.Background(), res.Snapshot.ID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("second DeleteSnapshot = %v, want snapshot.ErrSnapshotNotFound", err)
	}
	if _, err := uc.DeleteSnapshot(context.Background(), "snap-never"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("DeleteSnapshot(never) = %v, want snapshot.ErrSnapshotNotFound", err)
	}
}

// TestSnapshotRegistryIsStableAndHidesDeleted pins the registry directly: the
// service is thin over it, and the ordering is the list response's contract.
func TestSnapshotRegistryIsStableAndHidesDeleted(t *testing.T) {
	r := snapshot.NewSnapshotRegistry()
	for _, id := range []string{"snap-c", "snap-a", "snap-b"} {
		r.Put(snapshot.Snapshot{ID: id, Status: snapshot.SnapshotStatusCreated})
	}
	r.MarkDeleted("snap-b")

	all, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []string
	for _, s := range all {
		ids = append(ids, s.ID)
	}
	if want := []string{"snap-a", "snap-c"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("List ids = %v, want %v (sorted, deleted hidden)", ids, want)
	}

	if _, err := r.Get("snap-b"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("Get(deleted) = %v, want snapshot.ErrSnapshotNotFound", err)
	}
	if _, err := r.Get("snap-never"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("Get(missing) = %v, want snapshot.ErrSnapshotNotFound", err)
	}
	// The delete response needs the record it just deleted.
	if got, err := r.GetIncludingDeleted("snap-b"); err != nil || got.Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("GetIncludingDeleted(snap-b) = %+v, %v; want the deleted record", got, err)
	}
	if _, err := r.GetIncludingDeleted("snap-never"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("GetIncludingDeleted(missing) = %v, want snapshot.ErrSnapshotNotFound", err)
	}

	// Put does not hand a caller's slice or struct back by reference: the stored
	// record is a value.
	live, err := r.Live()
	if err != nil {
		t.Fatalf("Live: %v", err)
	}
	if want := []string{"snap-a", "snap-c"}; !reflect.DeepEqual(live, want) {
		t.Fatalf("Live ids = %v, want %v", live, want)
	}
}
