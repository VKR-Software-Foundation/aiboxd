package tests

import (
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// The host route to the guest subnet is added, addressed on both veth ends,
// shares the one computed subnet, and is removed on detach and failure.

// TestEgressEmitsTheHostRouteToTheGuestSubnet pins the RETURN PATH on the host.
//
// Without it a guest packet leaves (veth → host → masquerade → uplink), the
// reply arrives at the host, and the host has no route for the guest's /30: the
// only device that could carry it is the veth, which sits on a different
// subnet, so the reply is dropped and the guest sees "Network unreachable"
// while every setup step reported success.
//
// The route names the DEVICE, so it works whether or not the peer is on the
// same subnet — the veth pair is its own /30, separate from the TAP's.
//
// Mutation checks that redden this:
//   - deleting the `ip route add` step from Egress (the defect);
//   - spelling the destination as the guest's address (/30) instead of the
//     network — the expected value here is computed, not copied;
//   - emitting the host route before the veth exists or before it is up, which
//     `ip route add ... dev` rejects and which the positional assert catches;
//   - dropping `dev <vh->`, which leaves the route ambiguous.
func TestEgressEmitsTheHostRouteToTheGuestSubnet(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]
	vh := vethHostName(att.NetworkID())

	want := wantedGuestNetwork(t, "sb-1")
	// The helper above recomputes the prefix from the guest's own address; it
	// must agree with the TAP segment the derivation reports, which is what
	// HostNet names. It must NOT be GuestNet: that field is the VETH segment,
	// a different /30 that holds only the two veth ends, and matching it was
	// the live defect.
	if want != wantSubnetFor(t, att.NetworkID()).HostNet {
		t.Fatalf("computed guest network = %q, want the subnet derivation's TAP segment %q", want,
			wantSubnetFor(t, att.NetworkID()).HostNet)
	}

	iRoute := findIndex(lines, "ip route add", want+" dev "+vh)
	if iRoute < 0 {
		t.Fatalf("Egress never emitted `ip route add %s dev %s`; a reply from the internet "+
			"has no route back to the guest. Emitted:\n  %s", want, vh, strings.Join(lines, "\n  "))
	}

	// The device must already exist and be up: `ip route add <net> dev <dev>`
	// fails with "Cannot find device" otherwise.
	iVeth := findIndex(lines, "ip link add "+vh)
	iUp := findIndex(lines, "ip link set "+vh+" up")
	if !(iVeth >= 0 && iVeth < iRoute) {
		t.Errorf("host route (index %d) came at/before the veth creation (index %d); the device "+
			"it names must exist first", iRoute, iVeth)
	}
	if !(iUp >= 0 && iUp < iRoute) {
		t.Errorf("host route (index %d) came before the host end was brought up (index %d)",
			iRoute, iUp)
	}

	// The add and its delete must name the same destination or the teardown
	// leaves a route behind.
	if del := findIndex(lines, "ip route del"); del >= 0 {
		t.Errorf("Egress emitted an `ip route del` (index %d); nothing failed, so nothing "+
			"should have been unwound", del)
	}
}

// TestEgressAddressesBothVethEnds pins the NETNS side of the pair.
//
// The fatal first defect: Egress addressed only the host end (vh-*) at
// 10.0.1.2/30 and left the in-namespace end (vg-*) with NO address. Inside the
// netns there was therefore no route to the host peer, so a guest packet to
// 1.1.1.1 matched only the TAP's connected /30, found no other route, and the
// NAMESPACE answered "Network unreachable" — the packet never reached the host
// at all, so nothing on the host side could have helped.
//
// A point-to-point /30 needs both ends addressed. The expected netns address is
// the one naming.SubnetFor derives for this sandbox's NetworkID — read from the
// derivation, not from the argv it is being compared against — so the two ends
// cannot drift apart and a leftover shared literal cannot satisfy the lookup.
//
// Mutation checks that redden this:
//   - removing the `ip netns exec <ns> ip addr add ... dev vg-*` step (the
//     defect);
//   - addressing the netns end with the HOST's address, a duplicate;
//   - putting the address on the host end instead of inside the netns (the
//     command would not be wrapped in `ip netns exec`);
//   - dropping the /30;
//   - giving the netns end a shared literal instead of the derived address.
func TestEgressAddressesBothVethEnds(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	ns := att.NetworkID()
	vg := vethGuestName(ns)
	lines := rec.Lines()[start:]

	subnet := wantSubnetFor(t, ns)
	want, hostIP := subnet.NetnsVethIP, subnet.HostVethIP
	if want == hostIP {
		t.Fatalf("derived netns end = %q = host end, want two distinct addresses", want)
	}

	iHost := findIndex(lines, "ip addr add", hostIP+"/", "dev", vethHostName(ns))
	iGuest := findIndex(lines, "ip netns exec "+ns+" ip addr add", want+"/", "dev", vg)
	if iHost < 0 {
		t.Fatalf("the host end was never addressed %s; emitted:\n  %s", hostIP,
			strings.Join(lines, "\n  "))
	}
	if iGuest < 0 {
		t.Fatalf("the netns end %s was never addressed; without an address in the namespace "+
			"there is no route to the host peer and the guest's packets are dropped by the "+
			"namespace itself. Emitted:\n  %s", vg, strings.Join(lines, "\n  "))
	}

	// Both addresses must be on DIFFERENT ends of the pair: the host's on vh-*
	// in the root namespace, the netns's on vg-* inside the namespace.
	host := rec.Calls()[start+iHost]
	guest := rec.Calls()[start+iGuest]
	if hasPrefixArgs(host.Args, "netns", "exec") {
		t.Errorf("the host address was emitted inside the namespace: %q", host.Line())
	}
	if !strings.Contains(guest.Line(), vg) {
		t.Errorf("the netns address was not put on %s: %q", vg, guest.Line())
	}
	if strings.Contains(guest.Line(), hostIP+"/") {
		t.Errorf("the netns end was given the host's address %s: %q", hostIP, guest.Line())
	}
}

// TestEgressAddsTheNetnsDefaultRoute pins the netns's own way OUT.
//
// Addressing vg-* only gives the namespace a route to its veth /30. A guest
// packet to anything off-link (1.1.1.1) has to be forwarded by the namespace to
// the host peer, which needs a default route via that peer. Without it the
// namespace still has "no route to host" for every off-link destination, which
// is a second, independent way to see "Network unreachable".
//
// Mutation checks that redden this:
//   - removing the `ip netns exec <ns> ip route add default via ...` step;
//   - using the TAP's gateway (the guest's .1) as the next hop — that is the
//     guest's gateway, inside the namespace, and forwarding to it loops back;
//   - emitting the default route on the HOST (no `ip netns exec` wrapper),
//     which would override the host's real uplink;
//   - adding it before vg-* has an address, which `ip route add` rejects.
func TestEgressAddsTheNetnsDefaultRoute(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	ns := att.NetworkID()
	lines := rec.Lines()[start:]

	subnet := wantSubnetFor(t, ns)
	peer, tapGW := subnet.HostVethIP, subnet.HostIP
	iRoute := findIndex(lines, "ip netns exec "+ns+" ip route add default via "+peer)
	if iRoute < 0 {
		t.Fatalf("the namespace was never given a default route via %s; off-link traffic "+
			"would be dropped inside the namespace. Emitted:\n  %s", peer,
			strings.Join(lines, "\n  "))
	}
	c := rec.Calls()[start+iRoute]
	if strings.Contains(c.Line(), "via "+tapGW+" ") || strings.HasSuffix(c.Line(), "via "+tapGW) {
		t.Errorf("the netns default route points at %s, the TAP's address inside the same "+
			"namespace; that is the guest's gateway, not the host: %q", tapGW, c.Line())
	}
	// It must be INSIDE the namespace. findIndex matched the full prefix, which
	// includes `ip netns exec <ns>`, so an unwrapped `ip route add default via
	// <peer>` — which would replace the HOST's default route — cannot satisfy
	// the lookup above. This asserts the leaves only, the part that can still be
	// wrong: the next hop and the device.
	if !hasPrefixArgs(c.Args, "netns", "exec", ns, "ip", "route", "add", "default") {
		t.Errorf("netns default route = %q, want it executed inside namespace %s", c.Line(), ns)
	}
	if strings.Contains(c.Line(), tapGW+"/") {
		t.Errorf("netns default route names the TAP segment: %q", c.Line())
	}

	// Order: the peer must be up and addressed before a route can name it.
	iGuestAddr := findIndex(lines, "ip netns exec "+ns+" ip addr add", "dev", vethGuestName(ns))
	iUp := findIndex(lines, "ip netns exec "+ns+" ip link set "+vethGuestName(ns)+" up")
	if !(iGuestAddr >= 0 && iGuestAddr < iRoute) {
		t.Errorf("netns default route (index %d) came before the netns end was addressed "+
			"(index %d)", iRoute, iGuestAddr)
	}
	if !(iUp >= 0 && iUp < iRoute) {
		t.Errorf("netns default route (index %d) came before the netns end was up (index %d)",
			iRoute, iUp)
	}
}

// TestEgressRouteAndRuleShareOneComputedSubnet pins that the route and the
// MASQUERADE match are spelled identically.
//
// It is the test that passed while the live defect shipped, and its SCOPE is
// the reason: "the route and the rule agree" is invariant under using the wrong
// /30, because one wrong value flowing to every consumer is still every
// consumer agreeing. It is kept (agreement is still required) with its
// expectation now derived from the guest's address, but agreement is NOT
// evidence of correctness — TestEgressMatchesTheGuestSegmentNotTheVethSegment
// and TestEgressHostRouteIsTheGuestSegment are, because they compare against
// the guest rather than against the other consumer.
//
// Mutation that reddens this: spelling the route and the rule from two
// different sources (a literal in one of them), or the guest-address spelling
// `.10/30` instead of the network.
func TestEgressRouteAndRuleShareOneComputedSubnet(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]

	want := guestNetworkOf(t, att.IP())
	guestAddr := att.IP()

	// Both the route and the rule must name the SAME destination. Any
	// disagreement is the original single-source defect in miniature; agreement
	// on the WRONG destination is what the guest-segment tests cover.
	iRoute := findIndex(lines, "ip route add "+want+" dev")
	iRule := findIndex(lines, "-A POSTROUTING", "-s "+want)
	if iRoute < 0 || iRule < 0 {
		t.Fatalf("the route and the masquerade rule do not agree on %s; route=%d rule=%d\n  %s",
			want, iRoute, iRule, strings.Join(lines, "\n  "))
	}
	if findIndex(lines, "ip route add "+guestAddr+"/"+strconv.Itoa(naming.PrefixLen)+" dev") >= 0 {
		t.Errorf("the route was emitted with the guest-address spelling %s/%d instead of the "+
			"computed network %q:\n  %s", guestAddr, naming.PrefixLen, want,
			strings.Join(lines, "\n  "))
	}
}

// TestDetachRemovesTheHostRoute pins that teardown undoes the RETURN PATH
// BEFORE the device goes.
//
// A route to a device that has been deleted is not cleaned up by every kernel,
// and a stale route is a blackhole for whichever sandbox next derives that /30.
//
// Mutation checks that redden this:
//   - not removing the route at all (the defect);
//   - removing it AFTER `ip link del vh-*` — the positional assert;
//   - removing a different destination than the one Egress added (e.g. a
//     leftover shared literal instead of this sandbox's derived subnet).
func TestDetachRemovesTheHostRoute(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egress := egressSliceAdapter(rec, iptablesBackend)
	att, err := egress.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	vh := vethHostName(att.NetworkID())
	want := wantedGuestNetwork(t, "sb-1")

	before := len(rec.Lines())
	var errs []error
	egress.DeleteHostRoute(ctx(), att, att.HostPeer(), &errs)
	egress.DeleteHostVeth(ctx(), att.HostPeer(), &errs)
	if len(errs) != 0 {
		t.Fatalf("teardown: %v", errs)
	}
	after := rec.Lines()[before:]

	iDel := findIndex(after, "ip route del", want, "dev", vh)
	iVeth := findIndex(after, "ip link del "+vh)
	if iDel < 0 {
		t.Fatalf("Detach never removed the host route %s dev %s; a stale route to a deleted "+
			"device blackholes the next sandbox. Emitted:\n  %s", want, vh,
			strings.Join(after, "\n  "))
	}
	if iVeth < 0 {
		t.Fatalf("Detach never deleted the veth; emitted:\n  %s", strings.Join(after, "\n  "))
	}
	if !(iDel < iVeth) {
		t.Errorf("route delete (index %d) came after the veth delete (index %d); the route "+
			"names the device and must go first", iDel, iVeth)
	}
}

// TestEgressUnwindsTheHostRouteOnFailure pins the unwind.
//
// A failure after the route was added (here: the masquerade rule) leaves the
// host with a route into a veth that Egress is about to delete. The route must
// be reversed along with everything else.
//
// Mutation that reddens this: appending the route undo to `undo` only after the
// masquerade rule succeeds, or forgetting the route in the unwind.
func TestEgressUnwindsTheHostRouteOnFailure(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	before := len(rec.Lines())
	want := wantedGuestNetwork(t, "sb-1")
	vh := vethHostName(att.NetworkID())

	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if strings.Contains(c.Line(), "-A POSTROUTING") {
			return nil, errors.New("iptables: Permission denied")
		}
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		return nil, errNoOpinion
	}
	if _, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att); err == nil {
		t.Fatal("Egress returned nil after the masquerade rule failed")
	}
	after := rec.Lines()[before:]

	iAdded := findIndex(after, "ip route add "+want+" dev "+vh)
	iRemoved := findIndex(after, "ip route del "+want+" dev "+vh)
	iVethDel := findIndex(after, "ip link del "+vh)
	if iAdded < 0 {
		t.Fatalf("Egress never added the host route, so this test cannot see the unwind:\n  %s",
			strings.Join(after, "\n  "))
	}
	if iRemoved < 0 {
		t.Fatalf("a failed Egress left the host route %s dev %s in place; emitted after the "+
			"failure:\n  %s", want, vh, strings.Join(after, "\n  "))
	}
	if !(iAdded < iRemoved) {
		t.Errorf("route delete (index %d) came before the add (index %d)", iRemoved, iAdded)
	}
	if iVethDel >= 0 && !(iRemoved < iVethDel) {
		t.Errorf("route delete (index %d) came after the veth delete (index %d); a route to a "+
			"deleted device is not reliably cleaned up", iRemoved, iVethDel)
	}
}

// TestEgressIsIdempotentForAnAlreadyPresentHostRoute pins that a duplicated
// route does not fail the sandbox.
//
// A second Egress for the same namespace (a retry, or a create that was
// compensated and re-driven) hits "RTNETLINK answers: File exists". That is the
// desired end state, not a failure: treating it as one turns a recoverable
// retry into a failed sandbox.
//
// Mutation that reddens this: returning the error from `ip route add`
// unconditionally.
func TestEgressIsIdempotentForAnAlreadyPresentHostRoute(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, i int) ([]byte, error) {
		if out, err := inner(c, i); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		if isProxyARPReadBack(c) {
			return []byte("1\n"), nil
		}
		if strings.Contains(c.Line(), "ip route add ") && strings.Contains(c.Line(), " dev vh-") {
			return nil, errors.New("ip: RTNETLINK answers: File exists")
		}
		// The device read-back must name THIS sandbox's veth, or the retry is
		// indistinguishable from a collision and is refused. The argv carries
		// -4 (hostRouteDevice), so the match includes it.
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show") {
			return []byte(wantedGuestNetwork(t, "sb-1") + " dev " + vethHostName(att.NetworkID()) +
				" scope link\n"), nil
		}
		return nil, errNoOpinion
	}

	got, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress failed on an already-present host route, which is the end state it "+
			"wants: %v", err)
	}
	if got.HostPeer() == "" {
		t.Error("Egress returned an attachment with no HostPeer after tolerating a duplicate route")
	}
}

// TestDetachDoesNotRunHostRouteTeardownWithoutAPeer pins that the route removal
// is gated on the veth having existed.
//
// An attachment from a create that failed before Egress has no HostPeer, so
// there is no route to remove; emitting `ip route del` anyway would report an
// error for a route that was never added and turn a clean stop into a Failed
// sandbox.
//
// Mutation that reddens this: removing the `if att.HostPeer != ""` guard around
// the route teardown.
func TestDetachDoesNotRunHostRouteTeardownWithoutAPeer(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	before := len(rec.Lines())
	var errs []error
	egressSliceAdapter(rec, iptablesBackend).DeleteHostRoute(ctx(), att, att.HostPeer(), &errs)
	if len(errs) != 0 {
		t.Fatalf("DeleteHostRoute: %v", errs)
	}
	if findIndex(rec.Lines()[before:], "ip route del") >= 0 {
		t.Errorf("Detach removed a host route for an attachment that never had egress:\n  %s",
			strings.Join(rec.Lines()[before:], "\n  "))
	}
}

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
