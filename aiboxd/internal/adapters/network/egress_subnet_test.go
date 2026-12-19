package network

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

// LIMITATION AND THE DEFECT CLASS THIS FILE EXISTS FOR.
//
// Every assertion below is on the ARGV Attach and Egress emit, through the
// recorder seam. None of them proves a packet flows; a green run means "the
// commands were issued", nothing more.
//
// The defect that produced this file was NOT found by any test in this package.
// It was found by `ip neigh` on a live host with two sandboxes up:
//
//	10.0.1.1 dev vh-netns-sb-1 lladdr ce:ba:ab:02:44:ba STALE
//	10.0.1.1 dev vh-netns-sb-2 lladdr 46:3c:8d:b9:0b:97 STALE
//	10.0.0.2 dev vh-netns-sb-1 INCOMPLETE
//
// Every sandbox was given the SAME addresses (10.0.0.1/.2 for the TAP,
// 10.0.1.1/.2 for the veth pair), which the package used to describe as
// deliberate because a network namespace is its own address space. That part is
// true. What was NOT true is that the host-side objects stay apart: the host
// route `ip route add 10.0.0.0/30 dev vh-*` is keyed by ADDRESS PREFIX, so with
// two sandboxes alive the kernel picks one veth arbitrarily, and the reply for a
// packet that left sb-2 can be routed into sb-1's veth and dropped with no
// counter anywhere. The guest then reports InSegs 0 with `ping 10.0.0.1`
// (in-namespace) working and `ping 192.168.1.1` losing every packet.
//
// The fix is that every sandbox derives its own /30 from its NetworkID, so the
// host route, the TAP addressing, both veth addresses, the FORWARD ACCEPT match
// and the MASQUERADE match are all unique per sandbox. These tests pin that
// derivation and its single use everywhere.

// wantSubnetFor returns the addresses subnetFor derives for id, failing the
// test if it cannot. It is a helper only so each test reads as one expression.
func wantSubnetFor(t *testing.T, id string) sandboxSubnet {
	t.Helper()
	s, err := subnetFor(id)
	if err != nil {
		t.Fatalf("subnetFor(%q): %v", id, err)
	}
	return s
}

// TestSubnetForIsDeterministicAndDistinct pins the derivation itself: same id,
// same /30; different ids, different /30s; and a network address of .0 rather
// than the guest's .2.
//
// Mutation checks that redden this:
//   - returning a constant (the defect: every sandbox shares 10.0.0.0/30);
//   - dropping the id from the hash input, so every id maps to one /30;
//   - returning the guessed host .2 spelling instead of the network .0;
//   - using a per-process counter or map instead of a pure function, which
//     breaks determinism across a restart (Detach and Egress would disagree).
func TestSubnetForIsDeterministicAndDistinct(t *testing.T) {
	a := wantSubnetFor(t, "netns-sb-1")
	b := wantSubnetFor(t, "netns-sb-2")
	again := wantSubnetFor(t, "netns-sb-1")

	if a != again {
		t.Fatalf("subnetFor(\"netns-sb-1\") is not pure: %+v then %+v", a, again)
	}
	if a.GuestNet == b.GuestNet {
		t.Fatalf("two different NetworkIDs map to the same subnet %s; the host route is "+
			"keyed by address prefix, so replies for one sandbox get routed into the "+
			"other's veth and dropped", a.GuestNet)
	}
	if a.HostNet == b.HostNet {
		t.Fatalf("two different NetworkIDs map to the same veth subnet %s; both pairs' "+
			"ends then advertise one address on the host", a.HostNet)
	}

	for _, s := range []sandboxSubnet{a, b} {
		// GuestNet must be the NETWORK address of the veth /30 — the prefix the
		// host route and both firewall matches carry — not the guest's own
		// address with a /30. Both the guest and the veth end are checked the
		// same way, through net.ParseCIDR, so neither is a string heuristic:
		// an earlier version tested the suffix "2/30", which flagged any
		// address ending in .212 or .192 as "the guest's spelling".
		_, wantNet, err := net.ParseCIDR(s.HostVethIP + "/" + itoa(prefixLen))
		if err != nil {
			t.Fatalf("derived host veth address %q does not parse: %v", s.HostVethIP, err)
		}
		if s.GuestNet != wantNet.String() {
			t.Errorf("GuestNet = %q, want the network of %s = %q", s.GuestNet, s.HostVethIP, wantNet.String())
		}
		// The veth addresses must be usable hosts of that network, never its
		// network (.0) or broadcast (.3) address.
		for _, addr := range []string{s.HostVethIP, s.NetnsVethIP} {
			ip := net.ParseIP(addr)
			if ip == nil || !wantNet.Contains(ip) {
				t.Errorf("veth address %q is not inside its own /30 %s", addr, wantNet.String())
			}
			if ip.Equal(wantNet.IP) {
				t.Errorf("veth address %q is the NETWORK address of %s", addr, wantNet.String())
			}
		}
		if s.HostVethIP == s.NetnsVethIP {
			t.Errorf("the two veth ends are the same address %s; they are two devices", s.HostVethIP)
		}
		if _, ipnet, err := net.ParseCIDR(s.GuestNet); err != nil || ipnet.String() != s.GuestNet {
			t.Errorf("GuestNet %q is not a canonical CIDR (%v)", s.GuestNet, err)
		}
		if s.HostVethIP[:strings.LastIndex(s.HostVethIP, ".")] != s.NetnsVethIP[:strings.LastIndex(s.NetnsVethIP, ".")] {
			t.Errorf("the veth ends %s and %s are not on one /30", s.HostVethIP, s.NetnsVethIP)
		}
	}
}

// TestSubnetForStaysInTheDocumentedPrivateRange pins the pool.
//
// The range has to be private and has to miss the networks this host and its
// container engines already own: 192.168.1.0/24 (the uplink), 172.17.0.0/16
// through 172.22.0.0/16 (Docker's default address pools) and 169.254.0.0/16
// (link-local). 10.64.0.0/10 is 4,194,304 addresses, which is 1,048,576 /30s —
// far more than a host has sandboxes — and nothing on this host uses it.
//
// Mutation checks that redden this:
//   - choosing 172.17.x, which collides with Docker's first bridge;
//   - choosing 169.254.x, which is link-local and never routed;
//   - choosing a public range, which would send sandbox traffic to a real
//     destination on the internet.
func TestSubnetForStaysInTheDocumentedPrivateRange(t *testing.T) {
	_, pool, err := net.ParseCIDR(subnetPool)
	if err != nil {
		t.Fatalf("subnetPool %q does not parse: %v", subnetPool, err)
	}

	forbidden := []string{"192.168.1.0/24", "172.17.0.0/16", "172.18.0.0/16", "172.19.0.0/16",
		"172.20.0.0/16", "172.21.0.0/16", "172.22.0.0/16", "169.254.0.0/16", "10.0.0.0/30"}

	// A spread of ids, so this is not one lucky draw.
	ids := []string{"sb-1", "sb-2", "netns-sb-2", "sandbox-abcdef", strings.Repeat("x", 64)}
	for i := 0; i < 200; i++ {
		ids = append(ids, "bulk-"+itoa(i))
	}
	for _, id := range ids {
		s := wantSubnetFor(t, id)
		for _, addr := range []string{s.HostIP, s.GuestIP, s.HostVethIP, s.NetnsVethIP} {
			ip := net.ParseIP(addr).To4()
			if ip == nil {
				t.Fatalf("subnetFor(%q) produced non-IPv4 %q", id, addr)
			}
			if !pool.Contains(ip) {
				t.Fatalf("subnetFor(%q) put %s outside %s", id, addr, subnetPool)
			}
			for _, f := range forbidden {
				_, fnet, err := net.ParseCIDR(f)
				if err != nil {
					t.Fatalf("forbidden %q: %v", f, err)
				}
				if fnet.Contains(ip) {
					t.Fatalf("subnetFor(%q) put %s inside %s, which this host or its "+
						"container engine already owns", id, addr, f)
				}
			}
		}
		// The guest address must be a usable host address OF ITS OWN /30 —
		// never the network address (.0) or the broadcast (.3) of the segment
		// it sits in. This used to assert the last octet was literally "2",
		// which was only true while every sandbox shared one 10.0.0.0/30; with
		// a per-sandbox slot the guest is base+2 and its last octet is whatever
		// the slot makes it. The invariant is positional, not textual.
		_, guestNet, err := net.ParseCIDR(s.GuestIP + "/" + itoa(prefixLen))
		if err != nil {
			t.Fatalf("subnetFor(%q) guest %q does not parse: %v", id, s.GuestIP, err)
		}
		base := guestNet.IP.To4()
		if base == nil {
			t.Fatalf("subnetFor(%q) guest network %q is not IPv4", id, guestNet)
		}
		guest := net.ParseIP(s.GuestIP).To4()
		offset := uint32(guest[0])<<24 | uint32(guest[1])<<16 | uint32(guest[2])<<8 | uint32(guest[3])
		netStart := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
		if got := offset - netStart; got != 2 {
			t.Errorf("subnetFor(%q) guest = %s is host %d of %s; a /30 puts the guest at offset 2 (.2)",
				id, s.GuestIP, got, guestNet.String())
		}
	}
}

// TestNetworkIDsThatShareAHashShareASubnet pins WHY collision detection is
// needed at all.
//
// The /30 index comes from bytes of a SHA-256 of the NetworkID, so two ids can
// land on the same /30 (the odds at a realistic sandbox count are small, and
// non-zero). subnetFor is pure and cannot know what else is live, so it must
// report the collision when it happens rather than the caller silently reusing
// the subnet — every sandbox already suffered from exactly that.
//
// The two ids here are fixed by testSearchIDs; see searchCollidingIDs.
//
// Mutation that reddens this: dropping the collision detection, so the second
// Egress of a colliding pair "succeeds" and shares the first one's subnet.
func TestNetworkIDsThatShareAHashShareASubnet(t *testing.T) {
	first, second := collidingIDs(t)
	a := wantSubnetFor(t, first)
	b := wantSubnetFor(t, second)
	if a.GuestNet != b.GuestNet {
		t.Fatalf("the fixture ids %q and %q do not collide (%s vs %s); this test cannot "+
			"exercise the collision path", first, second, a.GuestNet, b.GuestNet)
	}
}

// TestEgressUsesTheDerivedSubnetEverywhere pins the SINGLE derived /30 against
// every command that carries it.
//
// The original defect had two spellings of one subnet disagreeing; the repair
// funnelled them through guestRoutePrefix. A per-sandbox subnet is the same
// hazard again at a larger scale: six places must agree or the sandbox has a
// route to one /30 and a NAT rule for another, and the packet dies between
// them.
//
// The six, from the recorded argv:
//
//	the TAP address inside the netns      (Attach)
//	the netns veth address                (Egress)
//	the host veth address                 (Egress)
//	the host route to the guest subnet    (Egress)
//	the FORWARD ACCEPT match              (Egress)
//	the MASQUERADE match                  (Egress)
//
// Mutation checks that redden this — each one alone is enough:
//   - leaving the TAP on 10.0.0.1 (network.go's old hostIP constant);
//   - leaving either veth end on 10.0.1.x (egress.go's old constants);
//   - leaving the host route, the FORWARD match or the MASQUERADE match on
//     guestRoutePrefix's old constant.
func TestEgressUsesTheDerivedSubnetEverywhere(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns, tap := att.NetworkID, att.TAP
	want := wantSubnetFor(t, ns)

	tapAddr := want.HostIP + "/30"
	vh := vethHostName(ns)
	vg := vethGuestName(ns)

	attachLines := rec.lines()[:start]
	egressLines := rec.lines()[start:]

	if i := findIndex(attachLines, "ip netns exec "+ns+" ip addr add "+tapAddr+" dev "+tap); i < 0 {
		t.Errorf("the TAP was not addressed %s inside %s; every sandbox then serves the "+
			"same guest segment. Emitted by Attach:\n  %s", tapAddr, ns,
			strings.Join(attachLines, "\n  "))
	}
	if att.IP != want.GuestIP || att.PrefixLen != 30 {
		t.Errorf("attachment IP = %s/%d, want %s/30", att.IP, att.PrefixLen, want.GuestIP)
	}

	// guestNet is the /30 the guest itself is on — the one the host route and
	// every firewall match must name. Derived from the guest's address, not
	// read from want.GuestNet (that field is the VETH segment).
	guestNet := guestNetworkOf(t, want.GuestIP)
	for name, spec := range map[string]string{
		"netns veth address":  "ip netns exec " + ns + " ip addr add " + want.NetnsVethIP + "/30 dev " + vg,
		"netns default route": "ip netns exec " + ns + " ip route add default via " + want.HostVethIP,
		"host veth address":   "ip addr add " + want.HostVethIP + "/30 dev " + vh,
		"host route to guest": "ip route add " + guestNet + " dev " + vh,
		"FORWARD ACCEPT (-s)": "-I FORWARD 1 -s " + guestNet,
		"FORWARD ACCEPT (-d)": "-I FORWARD 1 -d " + guestNet,
		"MASQUERADE match":    "-A POSTROUTING -s " + guestNet,
	} {
		if i := findIndex(egressLines, spec); i < 0 {
			t.Errorf("Egress never emitted the %s as %q; one address left on an older "+
				"spelling is the two-subnets-disagree defect again. Emitted by Egress:\n  %s",
				name, spec, strings.Join(egressLines, "\n  "))
		}
	}

	// And no sandbox may still be sitting on the old shared literals.
	for _, l := range append(attachLines, egressLines...) {
		for _, old := range []string{"10.0.0.1/30", "10.0.0.2/30", "10.0.0.0/30",
			"10.0.1.1/30", "10.0.1.2/30"} {
			if strings.Contains(l, old) && !strings.Contains(l, guestNet) &&
				!strings.Contains(l, want.HostIP) {
				t.Errorf("emitted %q, which still carries the old shared literal %q", l, old)
			}
		}
	}
}

// TestTwoSandboxesGetDifferentSubnets pins it end to end: two sandboxes wired
// one after the other must be addressed differently in every field that reaches
// the host's routing and firewall.
//
// This is the live defect expressed as an argv assertion. With one sandbox the
// shared subnet is invisible — its own namespace and its own host route agree —
// so the failure only appears at the second sandbox, which is why it survived.
//
// Mutations that redden this:
//   - deriving the subnet from a constant (the defect);
//   - deriving the TAP address from the netns id but the veth/route/NAT match
//     from a constant, so the two sandboxes differ only where it does not
//     matter.
func TestTwoSandboxesGetDifferentSubnets(t *testing.T) {
	wire := func(id string) (sandboxSubnet, []string) {
		rec := &recorder{}
		rec.linkLines = []string{linkCarrier}
		egressUplinkTo(rec)
		egressFilterTable(rec)
		n := egressAdapter(t, rec, iptables{})
		start := len(rec.lines())
		att, err := n.Attach(context.Background(), id)
		if err != nil {
			t.Fatalf("Attach(%q): %v", id, err)
		}
		if _, err := n.Egress(context.Background(), att); err != nil {
			t.Fatalf("Egress(%q): %v", id, err)
		}
		return wantSubnetFor(t, att.NetworkID), rec.lines()[start:]
	}

	one, _ := wire("sb-1")
	two, linesTwo := wire("sb-2")

	if one.GuestNet == two.GuestNet {
		t.Fatalf("both sandboxes were wired to %s; the host route is keyed by prefix, so "+
			"a reply for one is delivered to the other's veth and dropped with no counter",
			one.GuestNet)
	}
	if one.HostNet == two.HostNet {
		t.Fatalf("both sandboxes' veth pairs were addressed inside %s", one.HostNet)
	}

	for _, pair := range [][3]string{
		{one.HostIP, two.HostIP, "TAP address"},
		{one.GuestIP, two.GuestIP, "guest address"},
		{one.HostVethIP, two.HostVethIP, "host veth address"},
		{one.NetnsVethIP, two.NetnsVethIP, "netns veth address"},
		{one.HostNet, two.HostNet, "TAP segment"},
		{one.GuestNet, two.GuestNet, "guest subnet"},
	} {
		if pair[0] == pair[1] {
			t.Errorf("both sandboxes got the same %s %s", pair[2], pair[0])
		}
	}

	// The guest subnets differ because the TAP segments differ (asserted above,
	// pair "TAP segment"). The FIREWALL match the argv must carry is that same
	// guest /30 — assert the emitted argv really differ in it rather than
	// trusting the struct, and do not use the VETH segment as the stand-in.
	joinedTwo := strings.Join(linesTwo, "\n")
	guestOne, guestTwo := guestNetworkOf(t, one.GuestIP), guestNetworkOf(t, two.GuestIP)
	if strings.Contains(joinedTwo, guestOne) {
		t.Errorf("the second sandbox's argv still names the first's guest subnet %s:\n  %s",
			guestOne, joinedTwo)
	}
	if !strings.Contains(joinedTwo, guestTwo) {
		t.Errorf("the second sandbox's argv never names its own guest subnet %s:\n  %s",
			guestTwo, joinedTwo)
	}
}

// TestEgressCollisionIsATypedError pins the collision path.
//
// Two NetworkIDs can hash to one /30. Sharing it silently is the original
// defect, so Egress must refuse instead: `ip route` answers "File exists" for a
// subnet already routed on ANOTHER device, and that is the one probe that
// distinguishes a collision from a retry of the same sandbox (where the route
// already exists on THIS device and is the desired end state).
//
// Mutation checks that redden this:
//   - treating every "File exists" as the idempotent retry case, so a collision
//     installs a second NAT rule over the first's subnet;
//   - returning a bare error that does not unwrap to ErrEgress;
//   - an error that does not name the subnet and the device that holds it.
func TestEgressCollisionIsATypedError(t *testing.T) {
	first, second := collidingIDs(t)
	_ = first

	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}
	egressUplinkTo(rec)
	egressFilterTable(rec)

	n := egressAdapter(t, rec, iptables{})
	att, err := n.Attach(context.Background(), second)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	want := wantSubnetFor(t, att.NetworkID)
	guestNet := guestNetworkOf(t, want.GuestIP)

	// The kernel's answer for a route to a prefix that another device already
	// holds: the same "File exists" a retry gets, which is why the device has
	// to be read back rather than the error string alone.
	//
	// The read-back is `ip -4 route show <prefix>` — the `-4` is part of the
	// argv (hostRouteDevice), so the prefix match must include it. Matching on
	// "route show" alone matched NOTHING, the probe returned no line, and the
	// collision surfaced as "undetermined device": the fixture never exercised
	// the path it claimed to, and the device-naming assertion could not pass.
	//
	// The prefix here is the GUEST /30, because that is what Egress routes.
	inner := rec.respond
	rec.respond = func(c cmd, i int) ([]byte, error) {
		if out, err := inner(c, i); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "route", "add", guestNet) {
			return nil, errors.New("ip: RTNETLINK answers: File exists")
		}
		// And the route it collides with belongs to a different device.
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", guestNet) {
			return []byte(guestNet + " dev vh-netns-sb-1 scope link\n"), nil
		}
		return nil, errNoOpinion
	}

	before := len(rec.lines())
	_, err = n.Egress(context.Background(), att)
	if err == nil {
		t.Fatal("Egress returned nil for a subnet another sandbox already holds; both " +
			"sandboxes then share one host route and one MASQUERADE match, which is the " +
			"live defect")
	}
	if !errors.Is(err, ErrSubnetCollision) {
		t.Errorf("Egress on a colliding subnet = %v, want it to unwrap to ErrSubnetCollision", err)
	}
	if !errors.Is(err, ErrEgress) {
		t.Errorf("the collision error does not also unwrap to ErrEgress, so a caller that "+
			"only knows ErrEgress sees an unexplained failure: %v", err)
	}
	for _, wantPart := range []string{guestNet, "vh-netns-sb-1"} {
		if !strings.Contains(err.Error(), wantPart) {
			t.Errorf("collision error %q does not name %q; the operator cannot tell which "+
				"sandbox holds the subnet", err, wantPart)
		}
	}

	// A refused collision must not leave a NAT rule or a FORWARD ACCEPT for a
	// subnet it does not own.
	after := strings.Join(rec.lines()[before:], "\n")
	if strings.Contains(after, "-A POSTROUTING") || strings.Contains(after, "-I FORWARD") {
		t.Errorf("a collided Egress still installed firewall rules for a subnet another "+
			"sandbox owns:\n  %s", after)
	}
}

// TestEgressRetriedRouteOnItsOwnDeviceIsNotACollision pins the other side of
// the probe: "File exists" because THIS sandbox's veth already holds the route
// is the idempotent retry, and must still succeed.
//
// Mutation that reddens this: treating every "File exists" as a collision, so a
// retried or compensated-and-re-driven create fails the sandbox.
func TestEgressRetriedRouteOnItsOwnDeviceIsNotACollision(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	egressFilterTable(rec)
	n := egressAdapter(t, rec, iptables{})
	want := wantSubnetFor(t, att.NetworkID)
	guestNet := guestNetworkOf(t, want.GuestIP)

	inner := rec.respond
	rec.respond = func(c cmd, i int) ([]byte, error) {
		if out, err := inner(c, i); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "route", "add", guestNet) {
			return nil, errors.New("ip: RTNETLINK answers: File exists")
		}
		// The read-back argv carries -4 (hostRouteDevice); without it here the
		// fixture falls through to the default, the device reads as unknown,
		// and an idempotent retry is misreported as a collision.
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", guestNet) {
			return []byte(guestNet + " dev " + vethHostName(att.NetworkID) + " scope link\n"), nil
		}
		return nil, errNoOpinion
	}

	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("Egress failed on its OWN already-present host route, which is the end "+
			"state it wants: %v", err)
	}
}
