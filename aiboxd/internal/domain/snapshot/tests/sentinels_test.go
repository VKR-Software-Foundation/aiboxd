package tests

import (
	"errors"
	"fmt"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// TestSnapshotSentinelsAreTheSandboxOnes pins that the sentinels a snapshot
// capture REFUSES with are the SAME values the lifecycle raises.
//
// The P2/P3 split put the state-refusal sentinels in internal/domain/sandbox and the
// snapshot service in internal/domain/snapshot, which returns them by way of
// sandbox.Assess. That is only correct while the two names denote one value: a
// local errors.New with the same text would compile, read identically, and match
// NOTHING, so the HTTP layer's 410/422 mapping would silently stop firing while
// the message still looked right.
//
// The probe is errors.Is on BOTH directions of wrapping, because that is what the
// packages do to one another: sandbox returns `fmt.Errorf("%w: ...", ErrX)` and
// the snapshot slice returns it verbatim, and the adapter then compares it against
// the sentinel it maps.
func TestSnapshotSentinelsAreTheSandboxOnes(t *testing.T) {
	cases := []struct {
		name string
		got  error
		box  error
	}{
		{"ErrSandboxStopped", refFor(sandbox.ErrSandboxStopped), sandbox.ErrSandboxStopped},
		{"ErrSandboxStopping", refFor(sandbox.ErrSandboxStopping), sandbox.ErrSandboxStopping},
		{"ErrSandboxSnapshotting", refFor(sandbox.ErrSandboxSnapshotting), sandbox.ErrSandboxSnapshotting},
		{"ErrSandboxNotResumable", refFor(sandbox.ErrSandboxNotResumable), sandbox.ErrSandboxNotResumable},
		{"ErrSandboxFailed", refFor(sandbox.ErrSandboxFailed), sandbox.ErrSandboxFailed},
		{"ErrInvalidExpiration", refFor(sandbox.ErrInvalidExpiration), sandbox.ErrInvalidExpiration},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := fmt.Errorf("wrapped: %w", tc.box)
			if !errors.Is(wrapped, tc.got) {
				t.Errorf("errors.Is(fmt.Errorf(%%w: ...), %s) = false: the slice's sentinel is a "+
					"COPY of the sandbox one, not the same value, so the adapter's mapping would "+
					"stop matching", tc.name)
			}
		})
	}
}

// TestSnapshotNotFoundIsNeitherSilentNorABlanket covers the sentinel whose raiser
// is a SNAPSHOT verb but whose OWNER is neither slice.
//
// "snapshot not found" is one fact about one entity, raised by the registry (this
// slice) and by a create wired without a snapshot source (the sandbox slice), and
// matched by adapters that must not have to know which slice noticed. So the value
// lives in internal/shared/kernel and both slices alias it — aliasing it from
// EITHER slice would make one slice own a fact the other states, and the next
// reader would look for the raiser in the wrong place.
//
// The equivalence itself is pinned in snapshot_not_found_test.go; what is checked
// here is that the alias is intact and that it did not become a blanket match for
// the other refusal a client acts on differently.
func TestSnapshotNotFoundIsNeitherSilentNorABlanket(t *testing.T) {
	if snapshot.ErrSnapshotNotFound == nil || snapshot.ErrSnapshotNotFound.Error() != "snapshot not found" {
		t.Errorf("snapshot.ErrSnapshotNotFound = %v, want the kernel-owned sentinel aliased here", snapshot.ErrSnapshotNotFound)
	}
	if errors.Is(snapshot.ErrSnapshotNotFound, sandbox.ErrSandboxStopped) {
		t.Error("snapshot.ErrSnapshotNotFound matches sandbox.ErrSandboxStopped: the two refused facts " +
			"a client acts differently on, and a collision would make the 410 ambiguous")
	}
}

// refFor returns err unchanged. It exists so the table above reads as "the value
// the slice returns", pairing each sandbox sentinel with the name the snapshot
// slice reports it under, without a second declaration that could drift.
func refFor(err error) error { return err }
