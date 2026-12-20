package tests

import (
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// TestMachinesCarriesTheResolvedUser pins the identity the lifecycle records at
// provision time and the command slice reads back later.
//
// The sandbox package cannot name ports.Command (ports imports sandbox, so a
// Command field would close the cycle), so the registry stores a bare UserIDs and
// answers User(ref) (UserIDs, bool). The CALLER is what turns that into a
// command's uid/gid, and the two properties that matter to it are exercised here:
//
//   - a recorded ref reports exactly the ids that were recorded, and
//   - a ref with nothing recorded reports false, which is how the caller knows to
//     leave its zero value (root) alone rather than to invent an identity.
//
// A registry that defaulted the second case to a non-false answer would make every
// exec of an unprovisioned machine look resolved, which is the defect the identity
// tracking exists to prevent.
func TestMachinesCarriesTheResolvedUser(t *testing.T) {
	m := sandbox.NewMachines()
	const ref = sandbox.MachineRef(4242)

	if _, ok := m.User(ref); ok {
		t.Fatalf("User(%v) on an empty registry reported ok; nothing has been resolved", ref)
	}

	m.PutUser(ref, sandbox.UserIDs{UID: 1000, GID: 1000})
	got, ok := m.User(ref)
	if !ok {
		t.Fatalf("User(%v) reported ok=false after PutUser", ref)
	}
	if got.UID != 1000 || got.GID != 1000 {
		t.Fatalf("User(%v) = %+v, want uid 1000 gid 1000", ref, got)
	}

	// Drop forgets BOTH the handle and the identity: a stopped machine that kept a
	// stale user would hand the next sandbox at the same ref someone else's id.
	m.Drop(ref)
	if _, ok := m.User(ref); ok {
		t.Fatalf("User(%v) still reported a value after Drop", ref)
	}
}
