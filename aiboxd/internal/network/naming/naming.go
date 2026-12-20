// Package naming derives a sandbox's host-side identities: its netns handle,
// its TAP, its guest MAC and the two /30s the sandbox is addressed on.
//
// Everything here is a PURE function of the sandbox's NetworkID. That is the
// contract Attach and Detach depend on: they run in different processes and at
// different times, and they must name exactly the same namespace, device and
// subnet without consulting any state. The functions are exported because both
// the root adapter and the egress slice derive from them.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
)

// NetnsName is the namespace identity for a sandbox. It is the NetworkID the
// attachment reports, which the jailer resolves as <NetNSDir>/<NetworkID>
// (run.sh:574).
//
// The name is at most TapNameMaxLen bytes because the TAP name derived from the
// same id must fit IFNAMSIZ (run.sh:53-55).
func NetnsName(sandboxID string) string {
	return FitName("netns-", sandboxID)
}

// TapName is the TAP for a sandbox: at most TapNameMaxLen bytes.
func TapName(sandboxID string) string {
	return FitName("tap-", sandboxID)
}

// FitName builds prefix+sandboxID, cutting it to TapNameMaxLen WITHOUT losing
// identity.
//
// The previous implementation truncated the joined string, which kept only the
// first 9 (netns-) or 11 (tap-) characters of the id. Two sandboxes whose ids
// agreed for that many characters then shared a namespace AND a TAP name, so
// `ip netns add` failed for the second and Attach's cleanup (network.go cleanup,
// Attach's error path) ran `ip netns del` / `ip link del` on the FIRST sandbox's
// live namespace and device.
//
// The fix keeps the name readable when it already fits (the common case, and
// what makes `ip netns list` usable) and otherwise keeps as much of the id as
// the budget allows and appends a short hash of the FULL id. Two ids that differ
// anywhere — including only after the truncation point — therefore produce
// different suffixes, and the same id always produces the same name.
//
// The hash goes at the END so the human-readable part stays a prefix, and the
// separator is '_', which is not in the alphabet of the prefix ("netns-", "tap-")
// and cannot be confused with the '-' inside a sandbox id.
func FitName(prefix, sandboxID string) string {
	if len(prefix)+len(sandboxID) <= TapNameMaxLen {
		return prefix + sandboxID
	}
	suffix := hashSuffix(sandboxID)
	keep := TapNameMaxLen - len(prefix) - len(suffix) - 1
	if keep < 0 {
		return prefix + suffix
	}
	if keep > len(sandboxID) {
		keep = len(sandboxID)
	}
	return prefix + sandboxID[:keep] + "_" + suffix
}

// hashSuffix is a short deterministic digest of the FULL sandbox id.
//
// Nine hex characters (36 bits) is far more than a control plane needs to keep
// a handful of concurrent sandboxes apart, and it is the same width the demo
// pipeline uses for its short hashes. It is derived from the id alone — no
// process state, no counter — so Attach and Detach agree after a restart.
func hashSuffix(sandboxID string) string {
	sum := sha256.Sum256([]byte(sandboxID))
	return hex.EncodeToString(sum[:5])[:hashSuffixLen]
}

// hashSuffixLen is how many hex characters of the digest are appended.
const hashSuffixLen = 9

// MACForSandbox is the guest hardware address for sandboxID. It is
// deterministic so a test can predict it, and its first octet carries the
// locally-administered bit (0x02) so it can never collide with a vendor OUI.
//
// The demo pins aa:fc:00:00:00:01 (run.sh:57) for its single VM; that literal
// cannot be reused here because every sandbox in a control plane is addressed
// at once, so the same locally-administered convention is generated per id.
// The output is the six-octet lower-case colon form sandbox.Attachment requires.
func MACForSandbox(sandboxID string) string {
	sum := sha256.Sum256([]byte(sandboxID))
	return fmt.Sprintf("02:fc:%02x:%02x:%02x:%02x", sum[0], sum[1], sum[2], sum[3])
}

// SubnetPool is the address space every sandbox /30 is drawn from:
// 10.64.0.0/10, i.e. 10.64.0.0 - 10.127.255.255.
//
// WHY THIS RANGE:
//   - Private (RFC 1918). A sandbox address must never be a real destination on
//     the internet, or traffic that escaped the host route would be aimed at a
//     third party.
//   - 4,194,304 addresses = 1,048,576 /30s, so a hash collision is rare (and
//     detected when it happens, see Egress) while the pool is far larger than
//     any host's concurrent sandbox count.
//   - It does not overlap what this host's stack already owns: the uplink is
//     192.168.1.0/24, Docker's default address pools are 172.17.0.0/16 through
//     172.22.0.0/16, and link-local is 169.254.0.0/16. It also moves off
//     10.0.0.0/8's first /16, which is where container bridges and the demo
//     itself already sit.
//
// It is a starting choice, not a permanent one: changing the pool changes
// every sandbox's address, which is safe only because nothing outside the
// attachment (the guest learns its own address from kata, the host learns the
// route from Egress) has one baked in.
const SubnetPool = "10.64.0.0/10"

// PrefixLen is the one prefix length this topology proves: a /30 puts the host
// at .1 and the guest at .2 on one segment (run.sh:854). It is a constant
// because only the /30 network varies per sandbox, never its shape.
const PrefixLen = 30

// TapNameMaxLen is IFNAMSIZ minus the NUL: a TAP name is 15 bytes at most.
// Longer names are silently truncated by the kernel in some paths and rejected
// in others (run.sh:53-55).
const TapNameMaxLen = 15

// Subnet is one sandbox's private addressing, derived from its NetworkID. Both
// /30s are in SubnetPool and are unique to the sandbox.
type Subnet struct {
	// HostIP is the TAP's address INSIDE the netns: the guest's gateway.
	HostIP string
	// GuestIP is the guest's address on the TAP.
	GuestIP string
	// HostNet is the network address of the TAP segment ("a.b.c.0/30"): the
	// segment the GUEST is on, so it is the network the HOST ROUTE and the
	// FIREWALL MATCHES must use. It is GuestIP & /30 — HostIP is one below
	// GuestIP and is the TAP's address INSIDE the netns, so parsing it names
	// the same /30 either way.
	HostNet string
	// GuestNet is the network address of the VETH segment. It is a second /30
	// because the veth pair is a second point-to-point link: the TAP serves the
	// guest and has no uplink, so the host end of the pair is addressed
	// separately.
	//
	// NOT the guest's network, despite the field's name. It contains
	// NetnsVethIP and HostVethIP and nothing else; no forwarded packet ever
	// carries a source or destination on it. Using it as the MASQUERADE or
	// FORWARD match is the defect that dropped every guest packet — see
	// GuestRoutePrefix.
	GuestNet string
	// HostVethIP is the address on the HOST end of the veth pair.
	HostVethIP string
	// NetnsVethIP is the address on the end that stays inside the namespace.
	// It is the namespace's next hop, so it must exist: leaving it unaddressed
	// made the namespace answer "Network unreachable" for every guest packet.
	NetnsVethIP string
}

// SubnetFor returns the /30s sandboxID uses, deterministically.
//
// It mirrors MACForSandbox: a SHA-256 of the id, taken a byte at a time, with
// no process state and no counter, so Egress, a retried Egress, and a Detach
// after a restart all agree on the same addresses.
//
// A sandbox takes TWO consecutive /30s (the TAP segment and the veth segment),
// so the pool's 2^22 addresses are 2^19 slots of 8 addresses, and the index is
// 19 bits. Taking an index wider than that would run past the end of the /10;
// taking a narrower one (15 bits, as this did) makes three quarters of the pool
// unallocatable with no error to show for it.
//
// Two ids CAN land on the same slot — that is not prevented here, because a
// pure function cannot see what else is live — so Egress probes for the
// collision and refuses rather than sharing a subnet (ErrSubnetCollision).
func SubnetFor(sandboxID string) (Subnet, error) {
	_, pool, err := net.ParseCIDR(SubnetPool)
	if err != nil {
		return Subnet{}, fmt.Errorf("%w: subnet pool %q: %w", ErrPool, SubnetPool, err)
	}
	idx := SlotFor(sandboxID)

	base := pool.IP.To4()
	if base == nil {
		return Subnet{}, fmt.Errorf("%w: subnet pool %q is not IPv4", ErrPool, SubnetPool)
	}
	first := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	first += idx * 8 // 8 addresses = two /30s

	quad := func(off uint32) string {
		n := first + off
		return fmt.Sprintf("%d.%d.%d.%d", byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return Subnet{
		HostIP:      quad(1),
		GuestIP:     quad(2),
		HostNet:     quad(0) + "/" + itoa(PrefixLen),
		GuestNet:    quad(4) + "/" + itoa(PrefixLen),
		HostVethIP:  quad(6),
		NetnsVethIP: quad(5),
	}, nil
}

// SlotFor is the slot index a NetworkID hashes to: 19 bits, because the pool
// holds 2^22/2^3 = 2^19 slots of 8 addresses. It is separate from the address
// arithmetic so the collision fixture can find two ids sharing a slot without
// depending on how a slot becomes an address.
//
// It mirrors MACForSandbox's style — SHA-256 of the id, no process state — and
// mixes bytes 0..2 so all 19 bits are used rather than the low bits of one byte:
//
//	sum[0]<<11 | sum[1]<<3 | sum[2]>>5
//
// The previous form took 15 bits (sum[0]<<7 | sum[1]>>1 & 0x7fff), which reaches
// only 10.64.0.0-10.67.255.255: three quarters of SubnetPool was unallocatable
// and the collision rate was 16x the pool's size implies. TestSlotForLiteralVectors
// and TestSlotForUsesTheWholePool pin the width.
func SlotFor(sandboxID string) uint32 {
	sum := sha256.Sum256([]byte(sandboxID))
	return (uint32(sum[0])<<11 | uint32(sum[1])<<3 | uint32(sum[2])>>5) & 0x7ffff
}

// VethHostName is the host end of the veth pair for netns.
func VethHostName(netns string) string { return FitName("vh-", netns) }

// VethGuestName is the end of the veth pair that stays inside netns.
func VethGuestName(netns string) string { return FitName("vg-", netns) }

// GuestRoutePrefix is the HOST ROUTE destination and the network every firewall
// match (MASQUERADE, and both FORWARD ACCEPTs) is built from, so they cannot
// name different networks.
//
// It is the network containing the GUEST's address, which is the segment every
// forwarded packet's source lives on. It is derived from GuestIP through
// net.ParseCIDR, so the guest's own address is inside the answer by
// construction rather than by agreement.
//
// It used to compute the network from the VETH end, which is why a live sandbox
// with guest 10.75.239.10 got rules against 10.75.239.12/30 (.12-.15) and the
// guest's traffic matched none of them; and it once computed from a package
// constant, which was correct for one sandbox and wrong for two.
func GuestRoutePrefix(s Subnet) string {
	_, ipnet, err := net.ParseCIDR(s.GuestIP + "/" + itoa(PrefixLen))
	if err != nil {
		// SubnetFor builds GuestIP from four bytes, so it always parses; a
		// failure here means the field was overwritten, and returning an empty
		// match would install a rule that matches nothing (or everything).
		return ""
	}
	return ipnet.String()
}

// ErrPool is the wrapper for a subnet-pool misconfiguration. It is a separate
// value because the pool is a compile-time constant: reaching it means this
// package is wrong, not the host.
var ErrPool = errors.New("network: subnet pool")

// itoa is strconv.Itoa without the import, kept so the command table reads as
// the argv it is.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}
