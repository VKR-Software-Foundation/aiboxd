package tests

import (
	"context"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/fake/tests/support"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// The snapshot lock protects what a DELETE can invalidate: the record, the disk
// COPY a create makes from it, and the sandbox's recorded reference to it. It is
// held for the whole create-from-snapshot path, through Attach, Boot and the
// final Put, so a concurrent delete either runs before the create (which then
// refuses) or after it (so clearReferences sees the stored sandbox and clears
// its reference). A create parked in Boot therefore parks a delete of its source
// snapshot.

// readySource creates a Ready sandbox and captures it, returning the snapshot id
// and the repo both use cases share.
func readySource(t *testing.T, h *harness, repo *sandbox.Repo) string {
	t.Helper()
	src, err := snapshot.NewCreateSandbox(h.depsWithRepo(repo)).CreateSandbox(context.Background(), h.validCreateCommand())
	if err != nil {
		t.Fatalf("setup create: %v", err)
	}
	res, err := h.newSnapshotter(repo).SnapshotSession(context.Background(), snapshotCommand(src.CurrentSessionID()))
	if err != nil {
		t.Fatalf("setup snapshot: %v", err)
	}
	return res.Snapshot.ID
}

// TestSnapshotDeleteWaitsForCreateThroughBoot: the create is parked inside Boot
// while still holding the source snapshot's lock. The delete of that snapshot
// must WAIT for the whole create — including storage of the new sandbox — so
// clearReferences sees the sandbox and clears the reference the create recorded.
func TestSnapshotDeleteWaitsForCreateThroughBoot(t *testing.T) {
	h := newHarness()
	repo := sandbox.NewRepo()
	srcID := readySource(t, h, repo)

	entered := make(chan struct{})
	releaseBoot := make(chan struct{})
	var once sync.Once
	rt := &support.BlockingRuntime{Runtime: h.runtime}
	rt.BeforeBoot = func(spec sandbox.BootSpec) {
		once.Do(func() {
			close(entered)
			<-releaseBoot
		})
	}
	uc := snapshot.NewCreateSandbox(h.depsWithRuntime(rt, repo))
	svc := h.newSnapshotter(repo)

	createDone := make(chan error, 1)
	go func() {
		cmd := createFromSnapshotCommand(srcID)
		cmd.ID = "sb-bootparked"
		_, err := uc.CreateSandbox(context.Background(), cmd)
		createDone <- err
	}()

	select {
	case <-entered:
	case err := <-createDone:
		t.Fatalf("the create finished before reaching Boot (err=%v, calls=%v)", err, h.calls())
	case <-time.After(5 * time.Second):
		t.Fatal("the create never reached Boot")
	}

	waiting := h.waitSignal()
	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteSnapshot(context.Background(), srcID)
		deleteDone <- err
	}()

	select {
	case got := <-waiting:
		if got != "snapshot:"+srcID {
			close(releaseBoot)
			<-createDone
			<-deleteDone
			t.Fatalf("delete waited on lock %q, want the source snapshot lock", got)
		}
	case err := <-deleteDone:
		close(releaseBoot)
		<-createDone
		t.Fatalf("DeleteSnapshot completed (%v) while a create from it was still booting: "+
			"clearReferences can miss a sandbox that is not stored yet", err)
	case <-time.After(5 * time.Second):
		close(releaseBoot)
		<-createDone
		<-deleteDone
		t.Fatal("DeleteSnapshot never contended for the source snapshot lock")
	}
	select {
	case err := <-deleteDone:
		close(releaseBoot)
		<-createDone
		t.Fatalf("DeleteSnapshot completed (%v) while a create from it was still booting: "+
			"clearReferences can miss a sandbox that is not stored yet", err)
	default:
	}

	close(releaseBoot)
	if err := <-createDone; err != nil {
		t.Fatalf("the booting create failed: %v", err)
	}
	if err := <-deleteDone; err != nil {
		t.Fatalf("the waiting delete failed: %v", err)
	}
	sb, err := repo.Get("sb-bootparked")
	if err != nil {
		t.Fatalf("the created sandbox is not stored: %v", err)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q after the source was deleted: the create wrote a dangling reference", got)
	}
}

// TestSnapshotDeleteBeforeRestoreStillRefuses: holding the snapshot lock through
// the whole create does not open the window the lock was there for. A delete that
// wins the race before the create reaches Restore still refuses the create.
func TestSnapshotDeleteBeforeRestoreStillRefuses(t *testing.T) {
	h := newHarness()
	repo := sandbox.NewRepo()
	srcID := readySource(t, h, repo)

	// The create is parked INSIDE Restore, which is still under the lock.
	entered := make(chan struct{})
	releaseRestore := make(chan struct{})
	var once sync.Once
	blocking := h.blockingSnapshots()
	blocking.BeforeRestore = func(_, _ string) {
		once.Do(func() {
			close(entered)
			<-releaseRestore
		})
	}
	uc := snapshot.NewCreateSandbox(h.depsWithRepo(repo))
	svc := h.newSnapshotter(repo)

	createDone := make(chan error, 1)
	go func() {
		cmd := createFromSnapshotCommand(srcID)
		cmd.ID = "sb-restoreparked"
		_, err := uc.CreateSandbox(context.Background(), cmd)
		createDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the create never reached Restore")
	}

	waiting := h.waitSignal()
	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteSnapshot(context.Background(), srcID)
		deleteDone <- err
	}()
	select {
	case got := <-waiting:
		if got != "snapshot:"+srcID {
			close(releaseRestore)
			<-createDone
			<-deleteDone
			t.Fatalf("delete waited on lock %q, want the source snapshot lock", got)
		}
	case err := <-deleteDone:
		close(releaseRestore)
		<-createDone
		t.Fatalf("DeleteSnapshot completed (%v) while the create was inside Restore: the tree was "+
			"removed under a live copy", err)
	case <-time.After(5 * time.Second):
		close(releaseRestore)
		<-createDone
		<-deleteDone
		t.Fatal("DeleteSnapshot never contended for the source snapshot lock")
	}
	select {
	case err := <-deleteDone:
		t.Fatalf("DeleteSnapshot completed (%v) while the create was inside Restore: the tree was "+
			"removed under a live copy", err)
	default:
	}

	close(releaseRestore)
	if err := <-createDone; err != nil {
		t.Fatalf("the parked create failed: %v", err)
	}
	if err := <-deleteDone; err != nil {
		t.Fatalf("the waiting delete failed: %v", err)
	}
}
