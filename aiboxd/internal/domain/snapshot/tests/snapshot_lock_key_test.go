package tests

import (
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// The snapshot lock key is the ONE piece of state a create-from-snapshot and a
// delete/reap of the same snapshot must agree on. They are raised from different
// slices, so the key was implemented twice — an unexported concatenation in
// snapshot/usecase and an exported one in sandbox/ports — with nothing linking
// them. That compiles, reads identically, and silently splits the lock domain.
//
// The value pin below is the point of this file: a change to the format becomes a
// deliberate, test-visible act rather than a silent divergence. There was no red
// step to write here — the extraction is behaviour-preserving — so the behaviour
// is pinned by a literal and by equivalence instead.

// TestSnapshotLockKeyValueIsPinned pins the literal format. The colon is
// load-bearing: snapshot and sandbox ids share the [A-Za-z0-9.-] alphabet, so
// without it a bare snapshot id could name a sandbox lock.
func TestSnapshotLockKeyValueIsPinned(t *testing.T) {
	cases := map[string]string{
		"abc":      "snapshot:abc",
		"sb-1":     "snapshot:sb-1",
		"a.b":      "snapshot:a.b",
		"":         "snapshot:",
		"snap:x":   "snapshot:snap:x",
		"snapshot": "snapshot:snapshot",
	}
	for id, want := range cases {
		if got := kernel.SnapshotLockKey(id); got != want {
			t.Errorf("kernel.SnapshotLockKey(%q) = %q, want %q", id, got, want)
		}
		if got := sandbox.SnapshotLockKey(id); got != want {
			t.Errorf("sandbox.SnapshotLockKey(%q) = %q, want %q", id, got, want)
		}
	}
}

// TestSnapshotLockKeyIsOneValueAcrossTheSlices is the structural half: whatever
// remains exported on each side must produce the SAME key for the SAME id, so a
// future edit to one cannot split the domain. It is an equivalence test, not a
// red step: both sides are behaviour-preserving.
func TestSnapshotLockKeyIsOneValueAcrossTheSlices(t *testing.T) {
	for _, id := range []string{"abc", "sb-1", "a.b", "", "snapshot", "sess_x_1"} {
		k, s := kernel.SnapshotLockKey(id), sandbox.SnapshotLockKey(id)
		if k != s {
			t.Errorf("key for %q: kernel %q, sandbox %q — the two slices would take "+
				"different locks over one snapshot", id, k, s)
		}
	}
}

// TestSnapshotLockKeyNeverCollidesWithASandboxID proves the namespace property the
// colon exists for: no snapshot id can produce a key that is also a sandbox id.
func TestSnapshotLockKeyNeverCollidesWithASandboxID(t *testing.T) {
	for _, id := range []string{"abc", "sb-1", "a.b", "", "snapshot"} {
		key := kernel.SnapshotLockKey(id)
		if err := sandbox.ValidateSandboxID(key); err == nil {
			t.Errorf("SnapshotLockKey(%q) = %q is also a legal sandbox id: a snapshot lock "+
				"and a sandbox lock would collide", id, key)
		}
	}
}
