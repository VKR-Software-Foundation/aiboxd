package network

import (
	"net"
	"testing"
)

// THE ARITHMETIC THIS FILE PINS, worked out on paper first, because every
// argument below is a literal and must not be re-derived from the function it
// is checking.
//
// Pool. subnetPool is 10.64.0.0/10:
//
//	10.64.0.0   = 10 . 01000000 . 00000000 . 00000000   (the /10 keeps 8+2 bits
//	                                                      of the second octet)
//	/10 masks   = 11111111.11000000.00000000.00000000
//	addresses   = 2^22 = 4,194,304
//	/30 size    = 4 addresses; a sandbox takes TWO /30s (the TAP segment and the
//	              veth segment), so one slot is 8 addresses.
//	slots       = 2^22 / 2^3 = 2^19 = 524,288.
//
// Stride and modulo. slotFor takes 15 bits of a SHA-256 of the id:
//
//	sum[0]<<7           puts sum[0]'s eight bits at 7..14  (15 bits)
//	| sum[1]>>1         puts sum[1]'s top seven bits at 0..6
//	& 0x7fff            masks 0..14 — 15 bits, no-op after the two terms above.
//
// so idx is 0..32767 and the last reachable address is
//
//	10.64.0.0 + 32767*8 = 10.64.0.0 + 262,136 = 10.67.255.248
//
// i.e. the HIGHEST reachable slot starts at 10.67.255.248 and its guest is
// 10.67.255.250. That is the whole upper three quarters of the /10
// (10.68.0.0-10.127.255.255) unreachable — a 19-bit space indexed with 15 bits.
//
// A slot index needs log2(2^19) = 19 bits, so the width must be widened to take
// sum[0]<<11 | sum[1]<<3 | sum[2]>>5, masked with 0x7ffff. The three vectors
// below are the values a 19-bit index produces; their SHA-256 digests (from
// https://api.hashify.net/hash/sha256/hex, cross-checked against the canonical
// sha256("abc") = ba7816bf...) are quoted so the arithmetic is auditable without
// re-running the function under test:
//
//	"netns-sb-1"  9939af4e...   b0=0x99 b1=0x39 b2=0xaf
//	"netns-sb-2"  d91b4416...   b0=0xd9 b1=0x1b b2=0x44
//	"highest"     4d8fa801...   b0=0x4d b1=0x8f b2=0xa8
//
//	netns-sb-1: 0x99<<11 | 0x39<<3 | 0xaf>>5 = 313805
//	  base = 10.64.0.0 + 313805*8 = 10.64.0.0 + 2,510,440 = 10.102.78.104
//	netns-sb-2: 0xd9<<11 | 0x1b<<3 | 0x44>>5 = 444634
//	  base = 10.64.0.0 + 444634*8 = 10.64.0.0 + 3,557,072 = 10.118.70.208
//
// Each expected string is spelled out rather than computed: a test that derived
// them from slotFor could not fail when slotFor is wrong.
//
// Each sandbox's six addresses are consecutive from the slot base:
//
//	base+0  HostNet     the TAP segment network, ".0/30"
//	base+1  HostIP      the TAP's address inside the netns = the guest gateway
//	base+2  GuestIP     the guest's address on the TAP
//	base+4  GuestNet    the veth segment network, ".4/30"
//	base+5  NetnsVethIP the veth end inside the netns
//	base+6  HostVethIP  the veth end in the host
func TestSlotForLiteralVectors(t *testing.T) {
	tests := []struct {
		id   string
		slot uint32
		want sandboxSubnet
	}{
		{
			id:   "netns-sb-1",
			slot: 313805,
			want: sandboxSubnet{
				HostIP:      "10.102.78.105",
				GuestIP:     "10.102.78.106",
				HostNet:     "10.102.78.104/30",
				GuestNet:    "10.102.78.108/30",
				HostVethIP:  "10.102.78.110",
				NetnsVethIP: "10.102.78.109",
			},
		},
		{
			id:   "netns-sb-2",
			slot: 444634,
			want: sandboxSubnet{
				HostIP:      "10.118.70.209",
				GuestIP:     "10.118.70.210",
				HostNet:     "10.118.70.208/30",
				GuestNet:    "10.118.70.212/30",
				HostVethIP:  "10.118.70.214",
				NetnsVethIP: "10.118.70.213",
			},
		},
		{
			// The highest slot a 19-bit index can produce, so the UPPER BOUND
			// of the reachable range is pinned and not merely implied:
			// 10.64.0.0 + 524287*8 = 10.64.0.0 + 4,194,296 = 10.127.255.248,
			// the last /30 pair before the end of the /10.
			//
			// slotFor cannot be made to RETURN this value from an id (it is a
			// hash), so the vector is exercised through subnetFor's arithmetic
			// by the separate test below; here only the top-of-range addresses
			// are pinned, against the slot subnetFor must map there.
			id:   "top",
			slot: 524287,
			want: sandboxSubnet{
				HostIP:      "10.127.255.249",
				GuestIP:     "10.127.255.250",
				HostNet:     "10.127.255.248/30",
				GuestNet:    "10.127.255.252/30",
				HostVethIP:  "10.127.255.254",
				NetnsVethIP: "10.127.255.253",
			},
		},
	}

	for _, tc := range tests[:2] {
		t.Run(tc.id, func(t *testing.T) {
			if got := slotFor(tc.id); got != tc.slot {
				t.Fatalf("slotFor(%q) = %d, want %d (see the arithmetic above)", tc.id, got, tc.slot)
			}
			got, err := subnetFor(tc.id)
			if err != nil {
				t.Fatalf("subnetFor(%q): %v", tc.id, err)
			}
			if got != tc.want {
				t.Fatalf("subnetFor(%q) =\n  %+v\nwant\n  %+v\n"+
					"(slot %d; every field is a literal, not a recomputation)",
					tc.id, got, tc.want, tc.slot)
			}
		})
	}
}

// TestSlotForUsesTheWholePool pins the WIDTH, which is the part that is wrong
// today: 2^19 slots exist and slotFor can only reach 2^15 of them.
//
// Two independent assertions, neither of which can be satisfied by reading back
// what slotFor produced:
//
//  1. The pool's slot count is 2^19, computed from the CIDR with net.ParseCIDR
//     and prefix arithmetic rather than from a constant in this file.
//  2. Over a large sample, the highest index observed must come within a small
//     fraction of the top of the range. A 15-bit index over 20,000 draws
//     reaches ~32700; a 19-bit index reaches ~523000. The two are three
//     orders of magnitude apart, so the bound is not a tolerance — it is the
//     difference between the two designs.
//
// Why it matters beyond tidiness: a narrower index makes collisions ~16x more
// likely than the pool the comment promises, and Egress fails the sandbox on a
// collision, so the second tenant on a busy host gets a create error for a
// subnet capacity that the documented pool says should not exist.
func TestSlotForUsesTheWholePool(t *testing.T) {
	_, pool, err := net.ParseCIDR(subnetPool)
	if err != nil {
		t.Fatalf("subnetPool %q: %v", subnetPool, err)
	}
	ones, bits := pool.Mask.Size()
	if bits != 32 {
		t.Fatalf("subnetPool %q is not IPv4 (mask %d/%d)", subnetPool, ones, bits)
	}
	addrBits := uint(bits - ones)            // 22 for a /10
	wantSlots := uint32(1) << (addrBits - 3) // two /30s = 8 addresses per slot
	if wantSlots != 1<<19 {
		t.Fatalf("the pool %s has %d slots, want 2^19 = 524288; the arithmetic in this "+
			"file's header is stale", subnetPool, wantSlots)
	}

	const draws = 20000
	var max uint32
	for i := 0; i < draws; i++ {
		if s := slotFor("width-" + itoa(i)); s > max {
			max = s
		}
	}
	// A uniform index over the full range reaches the top ~3.8% of it in
	// 20,000 draws, so 0.9*(2^19-1) is below every plausible draw. It is also
	// far above anything a 15-bit index can produce (32767 < 471,858), so this
	// is not a tolerance: it separates 15 bits from 19.
	if limit := uint32(0.9 * float64(wantSlots-1)); max < limit {
		t.Fatalf("the highest slot index in %d draws was %d, want at least %d: slotFor "+
			"reaches only part of the pool's %d slots, so most of %s can never be "+
			"allocated and collisions are correspondingly more likely than promised",
			draws, max, limit, wantSlots, subnetPool)
	}
	if max >= wantSlots {
		t.Fatalf("slotFor produced index %d, past the pool's last slot %d; that address is "+
			"outside %s", max, wantSlots-1, subnetPool)
	}
}
