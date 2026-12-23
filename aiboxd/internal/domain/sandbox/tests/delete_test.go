package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// TestDeleteReadySandboxTearsDownPurgesAndRemoves is the delete contract for a
// sandbox that is still running: the VMM is stopped, the network detached, the
// artifact directory PURGED (not Discard-ed), and the aggregate removed from the
// repository.
func TestDeleteReadySandboxTearsDownPurgesAndRemoves(t *testing.T) {
	h := newSupport()
	repo := sandbox.NewRepo()
	h.repo = repo
	del := sandbox.NewDeleteSandbox(h.deps(), repo)
	sb := h.readySandbox(t)

	ref := sb.MachineRef()
	if ref == 0 {
		t.Fatal("fixture: create did not record a machine ref")
	}

	if _, err := del.DeleteSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("DeleteSandbox: %v", err)
	}

	stops := h.runtime.Stops()
	if len(stops) != 1 || stops[0] != ref {
		t.Errorf("runtime.Stops() = %v, want [%v]: delete did not tear down the running VMM", stops, ref)
	}
	if _, err := h.machines.Get(ref); !errors.Is(err, sandbox.ErrMachineNotFound) {
		t.Errorf("machines.Get(%v) = %v, want sandbox.ErrMachineNotFound: handle was not dropped", ref, err)
	}
	if len(h.network.Detached()) == 0 {
		t.Error("network.Detached() is empty: delete did not detach the sandbox network")
	}
	if got := h.artifacts.Purged(); !containsID(got, sb.ID()) {
		t.Errorf("artifact.Purged() = %v, want it to contain %q", got, sb.ID())
	}
	if got := h.artifacts.Discarded(); containsID(got, sb.ID()) {
		t.Errorf("artifact.Discarded() = %v: delete must use Purge, never Discard", got)
	}
	if _, err := repo.Get(sb.ID()); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Errorf("repo.Get(%q) after delete = %v, want sandbox.ErrSandboxNotFound", sb.ID(), err)
	}
	if repo.Live() != 0 {
		t.Errorf("repo.Live() = %d after delete, want 0", repo.Live())
	}
}

// TestDeleteStoppedPreservedSandboxRemovesThePreservedDisk is the landmine
// guard: a stopped sandbox has a preserved snapshot.ext4 that MUST be removed by
// delete, and Discard (create-failure cleanup) must NEVER be called on it.
func TestDeleteStoppedPreservedSandboxRemovesThePreservedDisk(t *testing.T) {
	h := newSupport()
	repo := sandbox.NewRepo()
	h.repo = repo
	del := sandbox.NewDeleteSandbox(h.deps(), repo)
	sb := h.readySandbox(t)

	if err := h.stopper(repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("StopSandbox: %v", err)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v after stop, want %v", sb.State(), sandbox.StateStopped)
	}
	if got := h.artifacts.Preserved(); !containsID(got, sb.ID()) {
		t.Fatalf("fixture: stop did not preserve the writable, Preserved() = %v", got)
	}

	if _, err := del.DeleteSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("DeleteSandbox: %v", err)
	}
	if got := h.artifacts.Purged(); !containsID(got, sb.ID()) {
		t.Errorf("artifact.Purged() = %v, want it to contain %q", got, sb.ID())
	}
	if got := h.artifacts.Discarded(); containsID(got, sb.ID()) {
		t.Errorf("artifact.Discarded() = %v: delete called Discard on a preserved sandbox", got)
	}
	if _, err := repo.Get(sb.ID()); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Errorf("repo.Get(%q) after delete = %v, want sandbox.ErrSandboxNotFound", sb.ID(), err)
	}
}

// TestDeletePurgeFailureKeepsTheRecord: if the disk cannot be removed, the
// aggregate must REMAIN so the client can retry the delete. Removing the record
// first would orphan the disk with nothing able to name it again.
func TestDeletePurgeFailureKeepsTheRecord(t *testing.T) {
	h := newSupport()
	repo := sandbox.NewRepo()
	h.repo = repo
	del := sandbox.NewDeleteSandbox(h.deps(), repo)
	sb := h.readySandbox(t)

	boom := errors.New("disk busy")
	h.artifacts.PurgeErr = boom

	_, err := del.DeleteSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("DeleteSandbox = %v, want the purge failure %v", err, boom)
	}
	if _, gerr := repo.Get(sb.ID()); gerr != nil {
		t.Fatalf("repo.Get(%q) after a failed purge = %v, want the record to remain", sb.ID(), gerr)
	}
	if repo.Live() != 1 {
		t.Errorf("repo.Live() = %d after a failed purge, want 1", repo.Live())
	}
}

// TestDeleteFailedSandboxTearsDownASurvivingMachine: a Failed sandbox may still
// hold a surviving VMM (ErrProcessSurvived keeps the handle resident). Delete
// must tear it down before purging the disk, or the guest keeps writing to a
// removed file.
func TestDeleteFailedSandboxTearsDownASurvivingMachine(t *testing.T) {
	h := newSupport()
	repo := sandbox.NewRepo()
	h.repo = repo
	del := sandbox.NewDeleteSandbox(h.deps(), repo)
	sb := h.readySandbox(t)
	ref := sb.MachineRef()

	h.runtime.FailStop(errors.New("vm refused to die"))
	if err := h.stopper(repo).StopSandbox(context.Background(), sb.ID()); !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("setup: StopSandbox = %v, want ErrProcessSurvived", err)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("setup: state = %v, want Failed", sb.State())
	}
	h.runtime.FailStop(nil) // the VM can now be killed
	before := len(h.runtime.Stops())

	if _, err := del.DeleteSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("DeleteSandbox on a Failed sandbox = %v", err)
	}
	if got := len(h.runtime.Stops()); got == before {
		t.Fatal("Runtime.Stop was not called: the surviving VMM was not torn down before the purge")
	}
	if _, err := h.machines.Get(ref); !errors.Is(err, sandbox.ErrMachineNotFound) {
		t.Fatalf("machines.Get(%v) = %v, want ErrMachineNotFound: handle survived", ref, err)
	}
	if got := h.artifacts.Purged(); !containsID(got, sb.ID()) {
		t.Errorf("artifact.Purged() = %v, want it to contain %q", got, sb.ID())
	}
	if _, err := repo.Get(sb.ID()); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Errorf("repo.Get(%q) after delete = %v, want sandbox.ErrSandboxNotFound", sb.ID(), err)
	}
}

// TestDeleteTeardownFailureKeepsTheRecord: a VMM that will not die leaves the
// aggregate in place for a retry, and nothing is purged underneath it.
func TestDeleteTeardownFailureKeepsTheRecord(t *testing.T) {
	h := newSupport()
	repo := sandbox.NewRepo()
	h.repo = repo
	del := sandbox.NewDeleteSandbox(h.deps(), repo)
	sb := h.readySandbox(t)

	h.runtime.FailStop(errors.New("vm refused to die"))

	if _, err := del.DeleteSandbox(context.Background(), sb.ID()); !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("DeleteSandbox = %v, want ErrProcessSurvived", err)
	}
	if _, gerr := repo.Get(sb.ID()); gerr != nil {
		t.Fatalf("repo.Get(%q) after a failed teardown = %v, want the record to remain", sb.ID(), gerr)
	}
	if got := h.artifacts.Purged(); len(got) != 0 {
		t.Errorf("artifact.Purged() = %v: the disk was purged while the VMM may still be alive", got)
	}
}

func containsID(list []string, want string) bool {
	for _, id := range list {
		if id == want {
			return true
		}
	}
	return false
}
