package network

import (
	"net"
	"strings"
	"testing"
)

// collidingIDs returns two NetworkIDs that subnetFor maps to the SAME /30.
//
// It is searched for rather than hardcoded so it cannot go stale: change the
// pool, the hash or the width and this keeps producing a real pair, and if the
// derivation ever stopped colliding at all it would fail loudly instead of the
// collision tests silently passing on a fixture that no longer collides.
//
// The search is bounded (a few hundred thousand ids against a 100k+ slot pool,
// which is the birthday regime) and is memoised for the whole test binary
// because it is a pure function of the derivation.
func collidingIDs(t *testing.T) (string, string) {
	t.Helper()
	if collisionFixture[0] != "" {
		return collisionFixture[0], collisionFixture[1]
	}
	seen := make(map[string]string, 1<<16)
	for i := 0; i < searchCollisionIDs; i++ {
		id := "collide-" + itoa(i)
		s, err := subnetFor(id)
		if err != nil {
			t.Fatalf("subnetFor(%q): %v", id, err)
		}
		if other, ok := seen[s.GuestNet]; ok {
			collisionFixture = [2]string{other, id}
			return other, id
		}
		seen[s.GuestNet] = id
	}
	t.Fatalf("no two of %d NetworkIDs shared a /30; a 2^18-slot pool must collide "+
		"well inside that range, so the derivation no longer works the way the "+
		"collision tests assume", searchCollisionIDs)
	return "", ""
}

// searchCollisionIDs bounds the fixture search. Two ids from a 2^18-slot pool
// collide with probability over 50% after ~600 draws and above 99% by ~1300, so
// 8192 leaves a wide margin without making the suite slow.
const searchCollisionIDs = 8192

// collisionFixture memoises the pair found by collidingIDs.
var collisionFixture [2]string

// TestSubnetForNeverCollidesUnderAHostLoad pins the property a pure hash cannot
// give by itself: for a realistic concurrent load, ids drawn from the same
// distribution a control plane uses must map to distinct /30s.
//
// THIS TEST'S PREMISE WAS WRONG, and the per-sandbox pool fix exposed it. The
// pool has 2^19 = 524,288 slots, so a birthday collision at 2,000 draws has
// expected count C(2000,2)/524288 ≈ 3.8 — collisions are EXPECTED, not a
// failure. The previous version demanded zero and passed only because it ran
// against a comment claiming a 2^18-slot pool while the code produced a 2^15
// index; a load test cannot prove a hash is collision-free, and asserting it
// would fail on a correct implementation.
//
// What is worth pinning is the RATE: the observed collisions must be in the
// birthday regime for the pool the code actually has, not orders of magnitude
// worse (which is what a too-narrow index produces — a 2^15 index gives ~61
// collisions at this load, 16x the expected count).
//
// Mutation that reddens this: narrowing the index, which inflates the count far
// past the bound below.
func TestSubnetForNeverCollidesUnderAHostLoad(t *testing.T) {
	const load = 2000
	seen := make(map[string]string, load)
	collisions := 0
	for i := 0; i < load; i++ {
		id := "netns-load-" + itoa(i)
		s := wantSubnetFor(t, id)
		if other, ok := seen[s.GuestNet]; ok {
			collisions++
			t.Logf("birthday collision at draw %d: %q and %q both on %s (expected at this load)",
				i, other, id, s.GuestNet)
			continue
		}
		seen[s.GuestNet] = id
	}

	// The pool's slot count, from the CIDR rather than from the code's idea of
	// it, so the expectation tracks subnetPool and not a stale comment.
	_, pool, err := net.ParseCIDR(subnetPool)
	if err != nil {
		t.Fatalf("subnetPool %q: %v", subnetPool, err)
	}
	ones, bits := pool.Mask.Size()
	slots := float64(uint64(1) << uint(bits-ones-3))
	expected := float64(load) * float64(load-1) / 2 / slots // C(n,2)/slots
	// Six times the birthday expectation is far above the ~4 a correct pool
	// yields and far below the ~61 a 2^15 index yields.
	if limit := 6 * expected; float64(collisions) > limit {
		t.Fatalf("%d sandboxes produced %d collisions, want at most %.0f for a %s pool "+
			"(birthday expectation %.1f); the slot index is too narrow for the pool",
			load, collisions, limit, subnetPool, expected)
	}
	if strings.Contains(subnetPool, "172.17") {
		t.Errorf("subnetPool %q overlaps Docker's default bridge", subnetPool)
	}
}
