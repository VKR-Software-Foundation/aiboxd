package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/contexts/snapshot"
)

// Creating a sandbox FROM a snapshot is a create whose disk comes from the
// snapshot instead of the image: the snapshot's disk is restored as the new
// sandbox's writable, the guest is re-provisioned with Resume (the restored
// rootfs already holds the guest-side state, exactly as for a resume), and the
// snapshot itself is never consumed.

// createFromSnapshotCommand is a create that names a snapshot.
func createFromSnapshotCommand(snapshotID string) sandbox.CreateCommand {
	h := newHarness()
	cmd := h.validCreateCommand()
	cmd.Image = ""
	cmd.SourceSnapshotID = snapshotID
	return cmd
}

// seedSnapshot stores a snapshot record about want, as a completed snapshot
// session would have left it, and returns the record.
func (h *harness) seedSnapshot(t *testing.T, snap snapshot.Snapshot) snapshot.Snapshot {
	t.Helper()
	if snap.ID == "" {
		t.Fatalf("seedSnapshot needs an id")
	}
	if snap.Status == "" {
		snap.Status = snapshot.SnapshotStatusCreated
	}
	h.registry.Put(snap)
	if !h.snapshots.HasSnapshot(snap.ID) {
		h.snapshots.Seed(snap.ID, []byte(`{}`))
	}
	return snap
}

// TestCreateFromSnapshotUsesRestoreAndAgentResume pins the whole path.
func TestCreateFromSnapshotUsesRestoreAndAgentResume(t *testing.T) {
	h := newHarness()
	h.registry = snapshot.NewSnapshotRegistry()
	uc := snapshot.NewCreateSandbox(h.deps())
	snap := h.seedSnapshot(t, snapshot.Snapshot{
		ID:              "snap-source",
		SourceSandboxID: "sb-old",
		Image:           "alpine:3.20",
		SizeBytes:       1024,
	})

	sb, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand(snap.ID))
	if err != nil {
		t.Fatalf("CreateSandbox from snapshot: %v", err)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
	if got := sb.Image().String(); got != snap.Image {
		t.Fatalf("sandbox image = %q, want the snapshot's %q", got, snap.Image)
	}

	// THE DISK: Restore, NOT Writable. Writable clones the IMAGE, which would
	// resurrect everything the snapshot's sandbox wrote.
	restored := h.snapshots.Restores()
	if len(restored) != 1 || restored[0].SnapshotID != snap.ID || restored[0].SandboxID != sb.ID() {
		t.Fatalf("snapshot Restore calls = %+v, want one for (%s, %s)", restored, snap.ID, sb.ID())
	}
	if got := h.artifacts.Writables(); len(got) != 0 {
		t.Fatalf("sandbox.ArtifactStore.Writable called %v: a create from a snapshot clones the SNAPSHOT", got)
	}
	if want := h.snapshots.RestoredWritable(sb.ID()); h.runtime.Specs()[0].WritablePath != want {
		t.Fatalf("sandbox.BootSpec.WritablePath = %q, want the restored writable %q",
			h.runtime.Specs()[0].WritablePath, want)
	}

	// THE GUEST: Resume, once, and Provision never.
	if n := h.agent.ResumeCalls(); n != 1 {
		t.Fatalf("agent.Resume called %d times, want 1", n)
	}
	if n := h.agent.ProvisionCalls(); n != 0 {
		t.Fatalf("agent.Provision called %d times, want 0: the restored rootfs holds the state", n)
	}

	// The record: a sandbox created from a snapshot reports the source.
	if got := sb.CurrentSnapshotID(); got != snap.ID {
		t.Fatalf("CurrentSnapshotID = %q, want the source snapshot %q", got, snap.ID)
	}

	// The snapshot is intact and still restorable.
	if !h.snapshots.HasSnapshot(snap.ID) {
		t.Fatal("create from a snapshot consumed it: the snapshot must be immutable")
	}
	if _, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand(snap.ID)); err != nil {
		t.Fatalf("second create from the same snapshot: %v", err)
	}
}

// TestCreateFromMissingSnapshotIs410: an unknown or deleted snapshot is a named
// 404 before anything is minted.
func TestCreateFromMissingSnapshotIs410(t *testing.T) {
	h := newHarness()
	h.registry = snapshot.NewSnapshotRegistry()
	uc := snapshot.NewCreateSandbox(h.deps())

	for _, id := range []string{"snap-never", "snap-", "sess_x"} {
		_, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand(id))
		if !errors.Is(err, snapshot.ErrSnapshotNotFound) {
			t.Fatalf("CreateSandbox(source=%q) = %v, want snapshot.ErrSnapshotNotFound", id, err)
		}
	}
	// A snapshot that was deleted names nothing.
	h.seedSnapshot(t, snapshot.Snapshot{ID: "snap-deleted", Image: "alpine:3.20"})
	h.registry.MarkDeleted("snap-deleted")
	if _, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand("snap-deleted")); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("CreateSandbox(deleted snapshot) = %v, want snapshot.ErrSnapshotNotFound", err)
	}
	// None of those refusals touched a disk or booted anything.
	if len(h.snapshots.Restores()) != 0 {
		t.Fatal("a refused create-from-snapshot restored a disk")
	}
	if len(h.runtime.Specs()) != 0 {
		t.Fatal("a refused create-from-snapshot booted a VM")
	}
	if got := h.ids.NewSnapshotID(); got != "snap-1" {
		t.Fatalf("id generator advanced to %q during refusals, want snap-1 still next", got)
	}
}

// TestCreateFromSnapshotRejectsImageToo: image and source are mutually exclusive.
// A command carrying both would leave "which disk does this sandbox boot"
// ambiguous, and a create is the wrong place to guess.
func TestCreateFromSnapshotRejectsImageToo(t *testing.T) {
	h := newHarness()
	h.registry = snapshot.NewSnapshotRegistry()
	uc := snapshot.NewCreateSandbox(h.deps())
	h.seedSnapshot(t, snapshot.Snapshot{ID: "snap-1", Image: "alpine:3.20"})

	cmd := h.validCreateCommand() // carries Image
	cmd.SourceSnapshotID = "snap-1"
	_, err := uc.CreateSandbox(context.Background(), cmd)
	if err == nil {
		t.Fatal("the use case with both image and source = nil error")
	}
	if !errors.Is(err, sandbox.ErrImageAndSource) {
		t.Fatalf("err = %v, want ErrImageAndSource (a 400)", err)
	}
	if len(h.snapshots.Restores()) != 0 || len(h.runtime.Specs()) != 0 {
		t.Fatal("the ambiguous command had a side effect")
	}
}

// TestCreateFromSnapshotRestoreFailureLeavesNoSandbox: a restore that fails is a
// creation failure. The sandbox never becomes Ready, its directory is cleaned up,
// and the SNAPSHOT survives so a retry can happen.
func TestCreateFromSnapshotRestoreFailureLeavesNoSandbox(t *testing.T) {
	h := newHarness()
	h.registry = snapshot.NewSnapshotRegistry()
	uc := snapshot.NewCreateSandbox(h.deps())
	snap := h.seedSnapshot(t, snapshot.Snapshot{ID: "snap-1", Image: "alpine:3.20"})
	boom := errors.New("no space left on device")
	h.snapshots.RestoreErr = boom
	sbID := "sb-failed-restore"
	cmd := createFromSnapshotCommand(snap.ID)
	cmd.ID = sbID

	sb, err := uc.CreateSandbox(context.Background(), cmd)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the restore failure", err)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
	if len(h.runtime.Specs()) != 0 {
		t.Fatal("a VM was booted although the restore failed")
	}
	// The create-failure cleanup removes the sandbox's own directory (safe: it
	// is new) and NEVER the snapshot. A store that failed part-way may have
	// created that directory before the reflink, so the cleanup does not depend
	// on Restore having reported success.
	if got := h.artifacts.DiscardedWritables(); len(got) != 1 || got[0] != sbID {
		t.Fatalf("DiscardWritable calls = %v, want [%s]", got, sbID)
	}
	if !h.snapshots.HasSnapshot(snap.ID) {
		t.Fatal("the snapshot was removed by a failed create")
	}
	// And the name is not held: a retry is a fresh create.
	retry := createFromSnapshotCommand(snap.ID)
	retry.ID = sbID
	if _, err := snapshot.NewCreateSandbox(h.deps()).CreateSandbox(context.Background(), retry); errors.Is(err, sandbox.ErrSandboxExists) {
		t.Fatal("the failed create left its name held")
	}
}

// TestCreateFromSnapshotDuplicateNameIsConflict: the duplicate rule is the
// ordinary create's, checked before the restore.
func TestCreateFromSnapshotDuplicateNameIsConflict(t *testing.T) {
	h := newHarness()
	h.registry = snapshot.NewSnapshotRegistry()
	snap := h.seedSnapshot(t, snapshot.Snapshot{ID: "snap-1", Image: "alpine:3.20"})
	repo := sandbox.NewRepo()
	uc := h.adopt(repo)

	first, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand(snap.ID))
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	cmd := createFromSnapshotCommand(snap.ID)
	cmd.ID = first.ID()
	if _, err := uc.CreateSandbox(context.Background(), cmd); !errors.Is(err, sandbox.ErrSandboxExists) {
		t.Fatalf("duplicate-name create = %v, want sandbox.ErrSandboxExists", err)
	}
}
