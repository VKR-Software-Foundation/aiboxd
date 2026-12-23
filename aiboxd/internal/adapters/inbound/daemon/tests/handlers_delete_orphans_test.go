package tests

import (
	"errors"
	"net/http"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// TestDeleteWithOrphanSnapshotCleanupFailureRemovesNothing: the
// deleteOrphanSnapshots cleanup runs BEFORE the sandbox is removed, so a
// cleanup failure answers 500 for a call that changed nothing and a retry
// still finds both the sandbox and its snapshot.
func TestDeleteWithOrphanSnapshotCleanupFailureRemovesNothing(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "srcfail").Snapshot
	h.store.DeleteErr = errors.New("disk busy")

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/srcfail?deleteOrphanSnapshots=true", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("DELETE with failing cleanup: status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}
	rec = h.get(t, "/v2/sandboxes/srcfail")
	wantStatus(t, rec, http.StatusOK)
	rec = h.get(t, "/v2/sandboxes/snapshots/"+snap.ID)
	wantStatus(t, rec, http.StatusOK)
}

// TestDeleteWithDeleteOrphanSnapshotsTrueRemovesSnapshotsFromTheDeletedSandbox:
// the SDK's delete({deleteOrphanSnapshots: true}) sends the literal query value
// "true"; every snapshot captured from the removed sandbox that nothing else
// references is reclaimed.
func TestDeleteWithDeleteOrphanSnapshotsTrueRemovesSnapshotsFromTheDeletedSandbox(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "srcdel").Snapshot

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/srcdel?deleteOrphanSnapshots=true", nil)
	wantStatus(t, rec, http.StatusOK)

	if got := h.store.Deleted(); len(got) != 1 || got[0] != snap.ID {
		t.Errorf("snapshot store deletes = %v, want [%s]", got, snap.ID)
	}
	rec = h.get(t, "/v2/sandboxes/snapshots/"+snap.ID)
	if rec.Code != http.StatusGone {
		t.Fatalf("GET deleted snapshot: status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSnapshotNotFound {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeSnapshotNotFound)
	}
}

// TestDeleteWithoutTruthyDeleteOrphanSnapshotsKeepsSnapshots: only the literal
// "true" triggers the cleanup — an absent parameter, "false" or any other value
// leaves the sandbox's snapshots intact.
func TestDeleteWithoutTruthyDeleteOrphanSnapshotsKeepsSnapshots(t *testing.T) {
	for _, target := range []string{
		"/v2/sandboxes/srckeep",
		"/v2/sandboxes/srckeep?deleteOrphanSnapshots=false",
		"/v2/sandboxes/srckeep?deleteOrphanSnapshots=1",
		"/v2/sandboxes/srckeep?deleteOrphanSnapshots=TRUE",
	} {
		t.Run(target, func(t *testing.T) {
			h := newSnapshotHarness(t)
			snap := h.mustSnapshot(t, "srckeep").Snapshot

			rec := h.do(t, http.MethodDelete, target, nil)
			wantStatus(t, rec, http.StatusOK)

			if got := h.store.Deleted(); len(got) != 0 {
				t.Errorf("snapshot store deletes = %v, want none", got)
			}
			rec = h.get(t, "/v2/sandboxes/snapshots/"+snap.ID)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET kept snapshot: status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
		})
	}
}
