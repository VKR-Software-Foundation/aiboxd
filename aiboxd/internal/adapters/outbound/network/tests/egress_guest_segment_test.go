package tests

import (
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"net"
	"strings"
	"testing"
)

// The rule, the host route and the nft backend all match the GUEST segment, not
// either veth end.
//
// The defect these tests exist for, stated once.
//
// Egress installed `-s <guest segment>/30` — the network containing the GUEST's
// address — for both the nat rule and the two FORWARD accepts. An earlier
// revision derived the same three matches from HostVethIP, the VETH segment:
// with two /30s per sandbox the two differ, and the rule then describes the only
// addresses that are never a forwarded packet's source. The tests that shipped
// with it compared the rule with the route — both derived by the same helper —
// so they passed while every packet was dropped upstream.

// TestEgressMatchesTheGuestSegmentNotTheVethSegment is the regression test for
// the live defect. It asserts, for each of the six consumers, that the match
// string is the network containing the GUEST's address.
//
// Mutation that reddens it (observed red; see the report): deriving the match
// from HostVethIP — `naming.GuestRoutePrefix` returning the veth /30 — which is
// the defect itself. Also red: any of the six iptables consumers naming a
// different prefix than the other five.
func TestEgressMatchesTheGuestSegmentNotTheVethSegment(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]

	if att.IP() == "" {
		t.Fatal("Egress returned an attachment with no guest address; the match cannot be checked " +
			"against the guest")
	}
	want := guestNetworkOf(t, att.IP())
	veth := vethNetworkOf(t, wantSubnetFor(t, att.NetworkID()).HostVethIP)
	if want == veth {
		t.Fatalf("this fixture's guest /30 and veth /30 are the same (%s); the test would pass "+
			"on either derivation and prove nothing", want)
	}

	consumers := []struct {
		name  string
		parts []string
	}{
		{"MASQUERADE source", []string{"-A POSTROUTING", "-s " + want, "-o " + provenUplink, "-j MASQUERADE"}},
		{"MASQUERADE presence check", []string{"-C POSTROUTING", "-s " + want}},
		{"FORWARD ACCEPT (source)", []string{"-I FORWARD 1", "-s " + want, "-j ACCEPT"}},
		{"FORWARD ACCEPT (destination)", []string{"-I FORWARD 1", "-d " + want, "-j ACCEPT"}},
		{"FORWARD presence check (source)", []string{"-C FORWARD", "-s " + want}},
		{"FORWARD presence check (destination)", []string{"-C FORWARD", "-d " + want}},
	}
	for _, c := range consumers {
		if findIndex(lines, c.parts...) < 0 {
			t.Errorf("%s was not emitted with the GUEST network %s (the network containing the "+
				"guest's own address %s); the guest's traffic matches neither the nat rule nor "+
				"the forward accepts and dies at the uplink. Emitted:\n  %s",
				c.name, want, att.IP(), strings.Join(lines, "\n  "))
		}
	}

	// And it must NOT be the veth segment. Separate assertion because "the
	// match is absent" and "the match is on the wrong /30" fail differently and
	// the second is the defect being fixed.
	if strings.Contains(strings.Join(lines, "\n"), "-s "+veth) {
		t.Errorf("a firewall match names the VETH segment %s; the guest is %s on %s, and the "+
			"veth /30 carries only the two veth ends. Emitted:\n  %s", veth, att.IP(), want,
			strings.Join(lines, "\n  "))
	}
}

// TestEgressHostRouteIsTheGuestSegment pins the return path on the guest /30.
//
// The host must be able to send a reply destined for the guest's own address
// out the veth device. Routing the VETH /30 to that device instead is a route
// for addresses no guest has: `.14 dev vh-*` is the device's own address, and
// a reply for `.10` still has no route, so it is dropped exactly as before —
// a route that exists and is wrong reads the same as a route that works until
// a packet arrives.
//
// Mutation that reddens it (observed red): `ip route add <vethNet> dev <vh>`,
// i.e. naming.GuestRoutePrefix returning the veth segment.
func TestEgressHostRouteIsTheGuestSegment(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]
	vh := vethHostName(att.NetworkID())

	want := guestNetworkOf(t, att.IP())
	veth := vethNetworkOf(t, wantSubnetFor(t, att.NetworkID()).HostVethIP)

	iRoute := findIndex(lines, "ip route add "+want+" dev "+vh)
	if iRoute < 0 {
		t.Fatalf("Egress never emitted `ip route add %s dev %s`; a reply for the guest's address "+
			"%s has no route and is dropped on the host. Emitted:\n  %s", want, vh, att.IP(),
			strings.Join(lines, "\n  "))
	}
	if want == veth {
		t.Fatalf("fixture: guest /30 == veth /30 (%s)", want)
	}
	if findIndex(lines, "ip route add "+veth+" dev "+vh) >= 0 {
		t.Errorf("the host route destinations the VETH segment %s, not the guest's %s; the host "+
			"still cannot route a reply to %s", veth, want, att.IP())
	}
}

// TestAttachmentCarriesTheDerivedGuestAddress closes the other half of the gap:
// the fixture above trusts att.IP, so att.IP must be the address the guest
// actually has. Egress writes it, so this pins that it writes the derivation's
// GuestIP and a /30, and that the attachment already carried that address
// BEFORE Egress touched it — otherwise att.IP is a value Egress invented and
// comparing the match against it would be circular a second time.
func TestAttachmentCarriesTheDerivedGuestAddress(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	fromAttach := att.IP()
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	testkit.ProxyARPAnswers(rec, "1")
	after, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}

	subnet := wantSubnetFor(t, after.NetworkID())
	if fromAttach != subnet.GuestIP {
		t.Errorf("the attachment reported guest address %q, but naming.SubnetFor derives %q; the "+
			"guest is not the address the tests and the firewall would agree on", fromAttach, subnet.GuestIP)
	}
	if after.IP() != fromAttach {
		t.Errorf("Egress changed the guest address from %q to %q", fromAttach, after.IP())
	}
	if after.PrefixLen() != naming.PrefixLen {
		t.Errorf("attachment prefix = /%d, want /%d", after.PrefixLen(), naming.PrefixLen)
	}
}

// TestDetachRemovesTheGuestSegmentRules pins the DELETE half. `iptables -D`
// matches on the specification, so a teardown naming the veth segment finds
// nothing, reports a rule gone (tolerated), and leaves the guest rule in place
// for the life of the host.
//
// The NAT delete is the interesting one and is asserted through its `-C` probe:
// the delete converges by deleting until the presence check fails, so the
// deletes it emits are bounded by what the check reports. On a recorder with no
// nat table the check never sees the rule and no `-D POSTROUTING` is emitted —
// that is the recorder's model, not the code — so the probe is what the rule's
// SUBNET is read from here. The two FORWARD deletes do emit, and are checked
// literally.
func TestDetachRemovesTheGuestSegmentRules(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egress := egressSliceAdapter(rec, iptablesBackend)
	att, err := egress.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	want := guestNetworkOf(t, att.IP())

	before := len(rec.Lines())
	var errs []error
	egress.DetachRule(ctx(), att, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	after := rec.Lines()[before:]

	// The MASQUERADE teardown is keyed by the probe's match: the delete loop
	// builds both from the same spec, so probing the guest /30 IS deleting it.
	if findIndex(after, "-t nat -C POSTROUTING", "-s "+want) < 0 {
		t.Errorf("Detach's MASQUERADE teardown does not probe the guest network %s; the delete it "+
			"drives is built from the same spec, so it would name the wrong rules. Emitted:\n  %s",
			want, strings.Join(after, "\n  "))
	}
	for _, parts := range [][]string{
		{"-D FORWARD", "-s " + want},
		{"-D FORWARD", "-d " + want},
	} {
		if findIndex(after, parts...) < 0 {
			t.Errorf("Detach never emitted %s against the guest network %s; the rule outlives the "+
				"sandbox. Emitted:\n  %s", strings.Join(parts, " "), want, strings.Join(after, "\n  "))
		}
	}
	// The veth segment must not appear in the teardown at all: a delete for a
	// rule that was never added leaks the real one.
	veth := vethNetworkOf(t, wantSubnetFor(t, att.NetworkID()).HostVethIP)
	if findIndex(after, "-D", veth) >= 0 || findIndex(after, "-C POSTROUTING", veth) >= 0 {
		t.Errorf("Detach names the VETH segment %s; the guest's rules are on %s. Emitted:\n  %s",
			veth, want, strings.Join(after, "\n  "))
	}
}

// TestNftBackendMatchesTheGuestSegment is the nft equivalent of the iptables
// regression test: the same three consumers, the same expectation computed from
// the guest's own address.
//
// Mutation that reddens it: masqueradeRuleBody / the saddr-daddr loop carrying
// the veth segment.
func TestNftBackendMatchesTheGuestSegment(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	att := egressAttachOK(t)
	before := len(rec.Lines())
	egress, err := egressSliceAdapter(rec, nftBackendOnly).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	lines := rec.Lines()[before:]

	want := guestNetworkOf(t, egress.IP())
	veth := vethNetworkOf(t, wantSubnetFor(t, att.NetworkID()).HostVethIP)

	for _, parts := range [][]string{
		{"ip aiboxd postrouting", "ip saddr " + want, "masquerade"},
		{"ip aiboxd forward", "ip saddr " + want, "accept"},
		{"ip aiboxd forward", "ip daddr " + want, "accept"},
	} {
		if findIndex(lines, parts...) < 0 {
			t.Errorf("nft never installed %s against the guest network %s (guest %s); the guest's "+
				"traffic is unmatched. Emitted:\n  %s", strings.Join(parts, " "), want, egress.IP(),
				strings.Join(lines, "\n  "))
		}
	}
	if strings.Contains(strings.Join(lines, "\n"), "ip saddr "+veth) ||
		strings.Contains(strings.Join(lines, "\n"), "ip daddr "+veth) {
		t.Errorf("nft matched the VETH segment %s; the guest is on %s", veth, want)
	}
}

// TestGuestRoutePrefixIsTheNetworkContainingTheGuest keeps the choke point
// itself honest without going through argv, so a caller added later cannot
// inherit a plausible-looking string from a field whose name says "Guest".
func TestGuestRoutePrefixIsTheNetworkContainingTheGuest(t *testing.T) {
	s := wantSubnetFor(t, "sb-1")
	want := guestNetworkOf(t, s.GuestIP)
	if got := naming.GuestRoutePrefix(s); got != want {
		t.Fatalf("naming.GuestRoutePrefix = %q, want the network containing the guest address %s "+
			"= %q (got the veth segment = %v)", got, s.GuestIP, want,
			got == vethNetworkOf(t, s.HostVethIP))
	}
	// The guest must actually be inside it, which is the property every
	// consumer depends on and no spelling check covers.
	_, ipnet, err := net.ParseCIDR(naming.GuestRoutePrefix(s))
	if err != nil {
		t.Fatalf("naming.GuestRoutePrefix returned unparsable %q: %v", naming.GuestRoutePrefix(s), err)
	}
	if !ipnet.Contains(net.ParseIP(s.GuestIP)) {
		t.Errorf("the guest address %s is not inside the matched network %s; the masquerade and "+
			"the forward accepts can never match its packets", s.GuestIP, ipnet)
	}
	if ipnet.Contains(net.ParseIP(s.HostVethIP)) || ipnet.Contains(net.ParseIP(s.NetnsVethIP)) {
		t.Errorf("the matched network %s contains a veth end (%s / %s); it is the veth segment, "+
			"not the guest's", ipnet, s.HostVethIP, s.NetnsVethIP)
	}
}
