package tests

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// "snapshot not found" is ONE fact about ONE entity, so one value must denote it
// whichever slice produced it.
//
// The split left sandbox/usecase holding a private errors.New with the same text
// as the registry's sentinel, and a local errors.New matches NOTHING outside its
// own package: a create that answered it would render 500 where every adapter
// expects 410 snapshot_not_found. The same text is not the same fact.
//
// internal/domain/snapshot/errors.go documents that ErrMisconfigured is
// DELIBERATELY distinct per slice ("a slice reports what IT was handed"). That
// reasoning does not apply here: a caller must be able to match a vanished
// snapshot without knowing which slice noticed.

// TestSnapshotNotFoundIsOneValueAcrossTheSlices pins that the name each slice
// exports denotes the SAME value, in both directions of wrapping.
func TestSnapshotNotFoundIsOneValueAcrossTheSlices(t *testing.T) {
	if sandbox.ErrSnapshotNotFound.Error() != snapshot.ErrSnapshotNotFound.Error() {
		t.Fatalf("texts differ: sandbox %q, snapshot %q; the wire code would be ambiguous",
			sandbox.ErrSnapshotNotFound, snapshot.ErrSnapshotNotFound)
	}
	wrapped := fmt.Errorf("wrapped: %w", sandbox.ErrSnapshotNotFound)
	if !errors.Is(wrapped, snapshot.ErrSnapshotNotFound) {
		t.Error("errors.Is(sandbox.ErrSnapshotNotFound, snapshot.ErrSnapshotNotFound) = false: the " +
			"sandbox-side sentinel is a COPY, so an adapter matching the snapshot one renders 500 " +
			"instead of 410 snapshot_not_found")
	}
	wrapped = fmt.Errorf("wrapped: %w", snapshot.ErrSnapshotNotFound)
	if !errors.Is(wrapped, sandbox.ErrSnapshotNotFound) {
		t.Error("errors.Is(snapshot.ErrSnapshotNotFound, sandbox.ErrSnapshotNotFound) = false: the " +
			"snapshot-side sentinel is a COPY, so a sandbox-scoped matcher misses it")
	}
}

// TestCreateWithNoSnapshotSourceAnswersTheShared404 is the reachable half of the
// same defect: a create wired WITHOUT the create-from-snapshot seam answers
// "this backend serves no snapshots" for a command that names one. That refusal
// is the same fact — the snapshot cannot be found — so it must be matchable as
// snapshot.ErrSnapshotNotFound, which is what the adapters map to 410.
//
// The daemon wires the seam, so this path is not reachable over HTTP today; it
// is reachable for any other wiring, and it is the path that would have reported
// a client error as a server bug.
func TestCreateWithNoSnapshotSourceAnswersTheShared404(t *testing.T) {
	h := newHarness()
	uc := sandbox.NewCreateSandbox(h.lifecycleDeps())

	_, err := uc.CreateSandbox(context.Background(), createFromSnapshotCommand("snap-any"))
	if err == nil {
		t.Fatal("CreateSandbox with no snapshot source = nil, want a refusal")
	}
	if !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("errors.Is(err, snapshot.ErrSnapshotNotFound) = false for %v: the sandbox slice "+
			"answered with its own copy of the sentinel, so the adapter maps a 410 to 500", err)
	}
}
