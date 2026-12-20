package tests

import (
	"aiboxd/internal/adapters/outbound/network/naming"
	"net"
	"strconv"
	"strings"
	"testing"
)

// Generated veth names fit IFNAMSIZ and the derived subnet never collides under
// a host load.

// TestVethNamesFitIFNAMSIZ pins the one kernel limit the veth names must
// respect. A name over 15 bytes is rejected by `ip link add` with "exceeds the
// maximum name length", which would fail every attach for a long sandbox id.
//
// The mutation that reddens this: `"veth-" + sandboxID` with no fitting.
func TestVethNamesFitIFNAMSIZ(t *testing.T) {
	long := "sandbox-" + strings.Repeat("a", 60)
	for _, n := range []string{vethHostName(long), vethGuestName(long)} {
		if len(n) > naming.TapNameMaxLen {
			t.Errorf("veth name %q is %d bytes; IFNAMSIZ allows %d", n, len(n), naming.TapNameMaxLen)
		}
	}
	// Both ends live in ONE namespace when Attach used a netns name; two
	// sandboxes must still never collide on the host side.
	if vethHostName("sb-1") == vethHostName("sb-2") {
		t.Error("vethHostName ignores the sandbox id")
	}
	if vethHostName("sb-1") == vethGuestName("sb-1") {
		t.Error("the two ends of one veth have the same name")
	}
}

// TestSubnetForNeverCollidesUnderAHostLoad pins the property a pure hash cannot
// give by itself: for a realistic concurrent load, ids drawn from the same
// distribution a control plane uses must map to distinct /30s in the birthday
// regime for the pool the code actually has.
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
		id := "netns-load-" + strconv.Itoa(i)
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
	// it, so the expectation tracks naming.SubnetPool and not a stale comment.
	_, pool, err := net.ParseCIDR(naming.SubnetPool)
	if err != nil {
		t.Fatalf("naming.SubnetPool %q: %v", naming.SubnetPool, err)
	}
	ones, bits := pool.Mask.Size()
	slots := float64(uint64(1) << uint(bits-ones-3))
	expected := float64(load) * float64(load-1) / 2 / slots // C(n,2)/slots
	// Six times the birthday expectation is far above the ~4 a correct pool
	// yields and far below the ~61 a 2^15 index yields.
	if limit := 6 * expected; float64(collisions) > limit {
		t.Fatalf("%d sandboxes produced %d collisions, want at most %.0f for a %s pool "+
			"(birthday expectation %.1f); the slot index is too narrow for the pool",
			load, collisions, limit, naming.SubnetPool, expected)
	}
	if strings.Contains(naming.SubnetPool, "172.17") {
		t.Errorf("naming.SubnetPool %q overlaps Docker's default bridge", naming.SubnetPool)
	}
}
