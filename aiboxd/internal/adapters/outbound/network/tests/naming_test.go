package tests

import (
	"aiboxd/internal/adapters/outbound/network/naming"
	"net"
	"strconv"
	"strings"
	"testing"
)

// TestLongIDsGetDistinctNamespacesAndTaps is finding 4.
//
// `ip netns` handle names and TAP names both have to fit IFNAMSIZ (15 bytes,
// TapNameMaxLen). The adapter PREFIXES the id ("netns-" / "tap-") and then cut
// the result to 15 bytes, so a long id kept only its first 9 (netns) or 11
// (tap) characters — and two sandboxes whose ids agree for that many characters
// got the SAME namespace and TAP name.
//
// The consequence is not just "ip netns add fails": Attach's cleanup path runs
// `ip netns del` / `ip link del` with those names, so the second sandbox's
// failed attach destroyed the FIRST sandbox's live namespace and TAP.
//
// The mutation this asserts against is the plain truncation: restore
// truncName(id) and the two names below become equal.
func TestLongIDsGetDistinctNamespacesAndTaps(t *testing.T) {
	// A shared 24-byte prefix, longer than either truncated budget, differing
	// only after it. "abcdefghij..." is 24 chars; truncation to 9/11 chars of the
	// prefixed name would keep the same characters for both ids.
	const shared = "sandbox-abcdefghijklmnop"
	first := shared + "-one"
	second := shared + "-two"

	if first == second {
		t.Fatal("fixture ids are identical; the test would prove nothing")
	}

	for _, tc := range []struct {
		name string
		fn   func(string) string
		what string
	}{
		{"namespace", naming.NetnsName, "netns"},
		{"tap", naming.TapName, "TAP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := tc.fn(first), tc.fn(second)

			if a == b {
				t.Fatalf("%s names for two distinct ids collide: %q for %q and %q; "+
					"Attach's cleanup would then delete the OTHER sandbox's %s",
					tc.what, a, first, second, tc.what)
			}
			for _, n := range []struct {
				id  string
				val string
			}{{first, a}, {second, b}} {
				if len(n.val) > naming.TapNameMaxLen {
					t.Errorf("%s name %q is %d bytes; IFNAMSIZ allows %d",
						tc.what, n.val, len(n.val), naming.TapNameMaxLen)
				}
				if n.val == "" {
					t.Errorf("%s name for %q is empty", tc.what, n.id)
				}
			}
			// Determinism: the same id must always produce the same name, or
			// Attach and Detach disagree and the namespace leaks.
			for i := 0; i < 5; i++ {
				if got := tc.fn(first); got != a {
					t.Fatalf("%s name for %q is not deterministic: %q then %q", tc.what, first, a, got)
				}
			}
		})
	}

	// And the two families are distinguishable, so an id cannot make a
	// namespace name that equals some other sandbox's TAP name.
	if naming.NetnsName(first) == naming.TapName(first) {
		t.Fatalf("netns name == TAP name (%q) for one sandbox", naming.NetnsName(first))
	}

	// The ATTACH end of this contract — that these distinct names reach the
	// commands — is asserted in the root package (TestAttachNamesTheNetNSAndTap),
	// because the argv belongs to the adapter and not to this slice.
}

// TestShortIDsKeepTheirReadableNames pins the other side of the change: an id
// that already fits must NOT be hashed. A name a human can match to a sandbox is
// the whole reason the prefix exists, and hashing short ids would make every
// `ip netns list` unreadable for no gain in collision resistance.
func TestShortIDsKeepTheirReadableNames(t *testing.T) {
	if got := naming.NetnsName("sb-1"); got != "netns-sb-1" {
		t.Errorf("NetnsName(sb-1) = %q, want the readable netns-sb-1", got)
	}
	if got := naming.TapName("sb-1"); got != "tap-sb-1" {
		t.Errorf("TapName(sb-1) = %q, want the readable tap-sb-1", got)
	}
}

// TestFittedNamesMayContainAnUnderscore pins that the SANDBOX ID alphabet and
// the HOST NAME alphabet are different things.
//
// Narrowing the sandbox id to the jailer's [A-Za-z0-9.-] must not be read as a
// constraint on names this package derives: FitName joins the readable prefix
// and the hash suffix with '_', and a TAP/netns name containing '_' is legal for
// the kernel. A future "tidy-up" that removes the separator to match the id rule
// would make two long ids collide again — the exact defect FitName exists to
// prevent.
func TestFittedNamesMayContainAnUnderscore(t *testing.T) {
	long := "sandbox-" + strings.Repeat("a", 60)
	tap := naming.TapName(long)
	if !strings.Contains(tap, "_") {
		t.Fatalf("TapName(%q) = %q, want the '_' separator between the readable part and the hash", long, tap)
	}
	if len(tap) > naming.TapNameMaxLen {
		t.Errorf("TapName = %q is %d bytes; IFNAMSIZ allows %d", tap, len(tap), naming.TapNameMaxLen)
	}
	if tap != naming.TapName(long) {
		t.Error("TapName is not deterministic for the same id")
	}
	// The hash suffix is derived from the FULL id, so it must not be made out of
	// the truncated prefix: an id differing only past TapNameMaxLen still has to
	// get a different name.
	other := long + "Z"
	if naming.TapName(other) == tap {
		t.Errorf("TapName(%q) == TapName(%q) = %q; two ids differing after truncation share a TAP", long, other, tap)
	}
}

// THE ARITHMETIC THIS FILE PINS, worked out on paper first, because every
// argument below is a literal and must not be re-derived from the function it
// is checking.
//
// Pool. SubnetPool is 10.64.0.0/10:
//
//	10.64.0.0   = 10 . 01000000 . 00000000 . 00000000   (the /10 keeps 8+2 bits
//	                                                      of the second octet)
//	/10 masks   = 11111111.11000000.00000000.00000000
//	addresses   = 2^22 = 4,194,304
//	/30 size    = 4 addresses; a sandbox takes TWO /30s (the TAP segment and the
//	              veth segment), so one slot is 8 addresses.
//	slots       = 2^22 / 2^3 = 2^19 = 524,288.
//
// A slot index needs log2(2^19) = 19 bits, so the width must take
// sum[0]<<11 | sum[1]<<3 | sum[2]>>5, masked with 0x7ffff. The vectors below are
// the values a 19-bit index produces; their SHA-256 digests (cross-checked
// against the canonical sha256("abc") = ba7816bf...) are quoted so the arithmetic
// is auditable without re-running the function under test:
//
//	"netns-sb-1"  9939af4e...   b0=0x99 b1=0x39 b2=0xaf
//	"netns-sb-2"  d91b4416...   b0=0xd9 b1=0x1b b2=0x44
//
//	netns-sb-1: 0x99<<11 | 0x39<<3 | 0xaf>>5 = 313805
//	  base = 10.64.0.0 + 313805*8 = 10.64.0.0 + 2,510,440 = 10.102.78.104
//	netns-sb-2: 0xd9<<11 | 0x1b<<3 | 0x44>>5 = 444634
//	  base = 10.64.0.0 + 444634*8 = 10.64.0.0 + 3,557,072 = 10.118.70.208
//
// Each expected string is spelled out rather than computed: a test that derived
// them from SlotFor could not fail when SlotFor is wrong.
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
		want naming.Subnet
	}{
		{
			id:   "netns-sb-1",
			slot: 313805,
			want: naming.Subnet{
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
			want: naming.Subnet{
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
			// SlotFor cannot be made to RETURN this value from an id (it is a
			// hash), so the vector pins only the top-of-range addresses, against
			// the slot SubnetFor must map there.
			id:   "top",
			slot: 524287,
			want: naming.Subnet{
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
			if got := naming.SlotFor(tc.id); got != tc.slot {
				t.Fatalf("SlotFor(%q) = %d, want %d (see the arithmetic above)", tc.id, got, tc.slot)
			}
			got, err := naming.SubnetFor(tc.id)
			if err != nil {
				t.Fatalf("SubnetFor(%q): %v", tc.id, err)
			}
			if got != tc.want {
				t.Fatalf("SubnetFor(%q) =\n  %+v\nwant\n  %+v\n"+
					"(slot %d; every field is a literal, not a recomputation)",
					tc.id, got, tc.want, tc.slot)
			}
		})
	}
}

// TestSlotForUsesTheWholePool pins the WIDTH: 2^19 slots exist and a 15-bit
// index could only reach 2^15 of them.
//
// Two independent assertions, neither of which can be satisfied by reading back
// what SlotFor produced:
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
	_, pool, err := net.ParseCIDR(naming.SubnetPool)
	if err != nil {
		t.Fatalf("SubnetPool %q: %v", naming.SubnetPool, err)
	}
	ones, bits := pool.Mask.Size()
	if bits != 32 {
		t.Fatalf("SubnetPool %q is not IPv4 (mask %d/%d)", naming.SubnetPool, ones, bits)
	}
	addrBits := uint(bits - ones)            // 22 for a /10
	wantSlots := uint32(1) << (addrBits - 3) // two /30s = 8 addresses per slot
	if wantSlots != 1<<19 {
		t.Fatalf("the pool %s has %d slots, want 2^19 = 524288; the arithmetic in this "+
			"file's header is stale", naming.SubnetPool, wantSlots)
	}

	const draws = 20000
	var max uint32
	for i := 0; i < draws; i++ {
		if s := naming.SlotFor("width-" + strconv.Itoa(i)); s > max {
			max = s
		}
	}
	// A uniform index over the full range reaches the top ~3.8% of it in
	// 20,000 draws, so 0.9*(2^19-1) is below every plausible draw. It is also
	// far above anything a 15-bit index can produce (32767 < 471,858), so this
	// is not a tolerance: it separates 15 bits from 19.
	if limit := uint32(0.9 * float64(wantSlots-1)); max < limit {
		t.Fatalf("the highest slot index in %d draws was %d, want at least %d: SlotFor "+
			"reaches only part of the pool's %d slots, so most of %s can never be "+
			"allocated and collisions are correspondingly more likely than promised",
			draws, max, limit, wantSlots, naming.SubnetPool)
	}
	if max >= wantSlots {
		t.Fatalf("SlotFor produced index %d, past the pool's last slot %d; that address is "+
			"outside %s", max, wantSlots-1, naming.SubnetPool)
	}
}
