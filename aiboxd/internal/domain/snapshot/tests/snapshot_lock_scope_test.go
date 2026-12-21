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

// The snapshot lock protects what a DELETE can invalidate: the record, and the
// disk COPY a create makes from it. It must not be held through Attach, Boot and
// Provision — that is the long half of a create, and holding it there parks every
// delete of the source snapshot behind a full boot for no protection at all (after
// Restore the create's disk is its own).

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

// TestSnapshotDeleteRunsWhileACreateIsBooting: the create is parked inside Boot.
// The delete of its SOURCE snapshot must complete — the copy it needed already
// exists — and the create must then finish.
func TestSnapshotDeleteRunsWhileACreateIsBooting(t *testing.T) {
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

	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteSnapshot(context.Background(), srcID)
		deleteDone <- err
	}()

	select {
	case err := <-deleteDone:
		if err != nil {
			t.Fatalf("DeleteSnapshot while a create was booting: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("DeleteSnapshot was parked for the whole create boot: the snapshot lock outlived Restore (locks=%d)", h.locks.Held())
	}

	close(releaseBoot)
	if err := <-createDone; err != nil {
		t.Fatalf("the booting create failed: %v", err)
	}
	sb, err := repo.Get("sb-bootparked")
	if err != nil {
		t.Fatalf("the created sandbox is not stored: %v", err)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q after the source was deleted: the create wrote a dangling reference", got)
	}
}

// TestSnapshotDeleteBeforeRestoreStillRefuses: releasing the lock before Boot must
// not open the window it was there for. A delete that wins the race before the
// create reaches Restore still refuses the create.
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

	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteSnapshot(context.Background(), srcID)
		deleteDone <- err
	}()
	select {
	case err := <-deleteDone:
		t.Fatalf("DeleteSnapshot completed (%v) while the create was inside Restore: the tree was "+
			"removed under a live copy", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(releaseRestore)
	if err := <-createDone; err != nil {
		t.Fatalf("the parked create failed: %v", err)
	}
	if err := <-deleteDone; err != nil {
		t.Fatalf("the waiting delete failed: %v", err)
	}
}
