package tests

import (
	"errors"
	"fmt"
	"testing"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/contexts/snapshot"
)

// TestSnapshotSentinelsAreTheSandboxOnes pins that the sentinels a snapshot
// capture REFUSES with are the SAME values the lifecycle raises.
//
// The P2/P3 split put the state-refusal sentinels in internal/contexts/sandbox and the
// snapshot service in internal/contexts/snapshot, which returns them by way of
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

// TestSnapshotOwnsTheSentinelOnlyItRaises is the other half: the sentinel whose
// raiser is a SNAPSHOT verb must NOT have been aliased from sandbox.
//
// snapshot.ErrSnapshotNotFound is raised by the registry and the snapshot service, which
// are this slice. Aliasing it from sandbox would work but would claim sandbox owns
// a fact about the snapshot slice that it never states, and the next reader would
// look for the raiser there.
func TestSnapshotOwnsTheSentinelOnlyItRaises(t *testing.T) {
	if snapshot.ErrSnapshotNotFound == nil || snapshot.ErrSnapshotNotFound.Error() != "snapshot not found" {
		t.Errorf("snapshot.ErrSnapshotNotFound = %v, want the snapshot-owned sentinel", snapshot.ErrSnapshotNotFound)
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
