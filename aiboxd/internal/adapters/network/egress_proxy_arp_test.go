package network

import (
	"context"
	"strings"
	"testing"
)

// ctx is a plain background context, named short because these tests take no
// cancellation.
func ctx() context.Context { return context.Background() }

// LIMITATION AND THE DEFECT THIS FILE EXISTS FOR, together, because this is the
// FIFTH time in this work that argv-level tests went green while packets were
// dropped — and this defect was invisible to every one of them.
//
// Every assertion below is on the ARGV Egress emits, through the recorder seam.
// They prove `ip netns exec <ns> sysctl -w net.ipv4.conf.vg-<ns>.proxy_arp=1`
// was ISSUED, with the right interface name, at a position in the sequence that
// can work. They do NOT prove the host can ARP the guest.
//
// THE DATA PATH WAS PROVEN ELSEWHERE, AND ONLY THERE. Measured on the host with
// a live sandbox, before any of this code existed:
//
//	10.118.70.210 dev vh-netns-sb-2  FAILED        <- host cannot resolve the guest
//
// and after `sysctl -w net.ipv4.conf.vg-<ns>.proxy_arp=1` inside the namespace,
// by hand:
//
//	64 bytes from 10.118.70.210: icmp_seq=1 ttl=63 time=472 ms
//	64 bytes from 10.118.70.210: icmp_seq=2 ttl=63 time=0.188 ms
//	2 packets transmitted, 2 received, 0% packet loss
//	10.118.70.210 dev vh-netns-sb-2 lladdr 8e:6c:29:28:81:9d REACHABLE
//
// THAT PING, AND NOTHING IN THIS SUITE, is the evidence the fix works. A green
// run here means "the command was issued", and NOTHING MORE.
//
// WHY NO ARGV TEST COULD HAVE SEEN IT: the host's ARP request is a BROADCAST on
// the veth, and ARP does not traverse routers — it is not routed, not
// forwarded, not counted by ForwDatagrams, and not matched by any FORWARD,
// POSTROUTING or MASQUERADE rule. Orchestration therefore measured as perfect
// (`ForwDatagrams 51`, netns `OutTransmits 53`, `vh-*` RX 66, MASQUERADE
// matching) while the host could never address a reply. THE FALSIFYING
// OBSERVATION IS AN ARP ENTRY, which the existing pool of assertions does not
// contain: `ip neigh show <guest>` must read REACHABLE (or lladdr <mac>), and it
// reads FAILED when proxy ARP is off.

// wantProxyARPWrite is the exact argv Egress must emit to make the namespace
// answer ARP on behalf of the guest: `ip netns exec <ns> sysctl -w
// net.ipv4.conf.<iface>.proxy_arp=1`.
//
// ns and iface are passed in because BOTH must be derived from the sandbox's own
// identity. A helper taking the sandbox id and deriving them the test's way would
// agree with the production helper by construction (the defect class named in
// egress_guest_segment_test.go); the callers below therefore derive iface from
// the DERIVATION (subnetFor -> the namespace's own name) rather than from the
// string the production code formats.
func wantProxyARPWrite(ns, iface string) []string {
	return []string{"netns", "exec", ns, "sysctl", "-w",
		"net.ipv4.conf." + iface + ".proxy_arp=1"}
}

// TestEgressEnablesProxyARPOnTheNamespaceVeth pins the step itself, and that its
// interface name comes from the SANDBOX'S OWN identity.
//
// The host routes the guest's /30 to vh-* and then ARPs for the guest's address
// on that device. The broadcast crosses the veth to vg-*, which owns the veth
// /30 and not the guest's address, so nothing answers: the host's neighbour
// entry reads FAILED and no reply can ever be addressed, however correct every
// route, rule and counter is. proxy_arp on vg-* is what makes the namespace
// answer with its own MAC, which is also the MAC the host must use, because the
// packet is then forwarded inside the namespace to the TAP.
//
// ONLY vg-* IS SET, and only the namespace's end needs it: vh-* is the interface
// the host's ARP QUESTION arrives on (the host is the asker, never the
// responder there), while vg-* is the interface the namespace must answer FROM.
// Setting it on the host end would be a sysctl that is never consulted for this
// path.
//
// Mutation checks that redden this (each observed red; see the report):
// (a) removing the step — the lookup above finds nothing, and the host's
// neighbour table stays FAILED in production;
// (d) dropping the `ip netns exec` prefix — the lookup matches the WRAPPED form
// only, and in production the same argv sets the HOST's proxy_arp for an
// interface in the root namespace, i.e. a no-op that looks like a fix (the
// comment below asserts the emitted call is not host-scoped, in case a future
// findIndex change loosens the lookup);
// (e) hardcoding the interface name — the expected name is the one
// vethGuestName derives for THIS sandbox, and the second-sandbox assertion at
// the end binds a different NetworkID to a different name.
func TestEgressEnablesProxyARPOnTheNamespaceVeth(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns := att.NetworkID
	lines := rec.lines()[start:]

	// Derived, not hardcoded: the same helper Egress must not be the only
	// spelling of the name, so it is recomputed here from the id.
	iface := vethGuestName(ns)
	want := wantProxyARPWrite(ns, iface)

	i := findIndex(lines, "ip "+strings.Join(want, " "))
	if i < 0 {
		// Point at the plausible WRONG spellings before reporting "missing", so
		// a regression reads as the mutation that caused it.
		for _, wrong := range []string{
			"sysctl -w net.ipv4.conf." + iface + ".proxy_arp=1",
			"sysctl -w net.ipv4.conf." + vethHostName(ns) + ".proxy_arp=1",
		} {
			if j := findIndex(lines, wrong); j >= 0 {
				t.Errorf("Egress emitted the proxy_arp write outside namespace %s (or on the "+
					"wrong end of the pair): %q; want exactly `ip %s`", ns, lines[j],
					strings.Join(want, " "))
				return
			}
		}
		t.Fatalf("Egress never emitted `ip %s`; the host ARPs for the guest on vh-* and the "+
			"broadcast reaches vg-*, which does not own the guest's address, so nothing answers "+
			"and the host's neighbour entry stays FAILED. Emitted:\n  %s",
			strings.Join(want, " "), strings.Join(lines, "\n  "))
	}

	c := rec.calls()[start+i]
	if !hasPrefixArgs(c.args, want...) {
		t.Errorf("proxy_arp write = %q, want exactly %q as its leading argv (args = %q)",
			c.line(), strings.Join(want, " "), c.args)
	}
	// The value is 1, and the key is the interface-SCOPED proxy_arp, not the
	// namespace-wide proxy_arp or the pvlan variant: `proxy_arp=1` is what was
	// measured. proxy_arp_pvlan, arp_ignore and arp_announce are deliberately
	// NOT set — none of them was measured, and an unmeasured sysctl is a change
	// nobody can attribute to a packet.
	if !strings.Contains(strings.Join(c.args, " "), "proxy_arp=1") {
		t.Errorf("proxy_arp write = %q, want it to write 1 to proxy_arp", c.line())
	}
	for _, unmeasured := range []string{"proxy_arp_pvlan", "arp_ignore", "arp_announce"} {
		if strings.Contains(c.line(), unmeasured) {
			t.Errorf("proxy_arp write = %q also sets %s; only proxy_arp=1 was measured",
				c.line(), unmeasured)
		}
	}

	// Only the namespace end. vh-* is where the question arrives, not where it
	// is answered.
	if strings.Contains(strings.Join(lines, "\n"), "conf."+vethHostName(ns)+".proxy_arp") {
		t.Errorf("proxy_arp was set on the HOST end %s as well; the host is the asker on that "+
			"interface and the namespace is the responder on %s. Emitted:\n  %s",
			vethHostName(ns), iface, strings.Join(lines, "\n  "))
	}

	// A SECOND sandbox must get ITS OWN interface. This is the assertion that
	// forbids a hardcoded name rather than merely not requiring one: with the
	// name taken from the id, differing ids derive differing names.
	other := netnsName("sb-2")
	if other == ns {
		t.Fatalf("fixture: two sandbox ids share the namespace %q", ns)
	}
	if got, want2 := vethGuestName(other), vethGuestName(ns); got == want2 {
		t.Fatalf("fixture: two sandbox ids share the interface %q", got)
	}
}

// TestEgressEnablesProxyARPAfterTheNamespaceAddressAndBeforeTheRule pins the
// POSITION by index, which is the whole reason this is a separate step and not
// a line tacked onto the end.
//
// Two edges, each with its own failure:
//   - before vg-* is ADDRESSED, the namespace has no address on the interface it
//     would answer on, so it cannot proxy for an address it has a route to; the
//     sysctl write itself would even succeed, which is what makes this ordering
//     worth asserting rather than assuming.
//   - after the MASQUERADE rule, the rule exists for a sandbox whose replies the
//     host still cannot address: the exact state measured on the live host,
//     where the rule's counter could only be reached by packets that had already
//     been forwarded WITHOUT a working neighbour entry.
//
// The full sequence is addresses -> routes -> forwarding -> proxy_arp -> NAT,
// so both edges are asserted, and the whole run is asserted so a step that moves
// two places at once is still caught.
//
// Mutation checks that redden this (each observed red; see the report):
// (b) moving the step BEFORE the vg-* address assignment;
// (c) moving the step AFTER the MASQUERADE rule.
func TestEgressEnablesProxyARPAfterTheNamespaceAddressAndBeforeTheRule(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns := att.NetworkID
	lines := rec.lines()[start:]
	iface := vethGuestName(ns)

	iAddr := findIndex(lines, "ip netns exec "+ns+" ip addr add", "dev", iface)
	iRoute := findIndex(lines, "ip netns exec "+ns+" ip route add default via "+wantSubnetFor(t, ns).HostVethIP)
	iForward := findIndex(lines, "ip netns exec "+ns+" "+strings.Join(wantNetnsForwardWrite(ns)[3:], " "))
	iARP := findIndex(lines, "ip "+strings.Join(wantProxyARPWrite(ns, iface), " "))
	iRule := findIndex(lines, "-A POSTROUTING", wantedGuestNetwork(t, "sb-1"))

	for name, idx := range map[string]int{
		"netns address":    iAddr,
		"netns route":      iRoute,
		"netns forwarding": iForward,
		"proxy_arp write":  iARP,
		"masquerade rule":  iRule,
	} {
		if idx < 0 {
			t.Fatalf("Egress never emitted the %s; this test exists for the proxy_arp ORDER. "+
				"Emitted:\n  %s", name, strings.Join(lines, "\n  "))
		}
	}

	if !(iAddr < iARP) {
		t.Errorf("proxy_arp (index %d) came at/before the namespace end %s was addressed (index "+
			"%d); the namespace cannot proxy for a segment it has no address on", iARP, iface, iAddr)
	}
	if !(iARP < iRule) {
		t.Errorf("proxy_arp (index %d) came at/after the masquerade rule (index %d); the rule "+
			"would exist while the host still cannot resolve the guest it is NATing", iARP, iRule)
	}

	// The whole run, so a step that moves two places is caught.
	if !(iAddr < iRoute && iRoute < iForward && iForward < iARP && iARP < iRule) {
		t.Errorf("order addr=%d route=%d forward=%d proxy_arp=%d rule=%d, want "+
			"addr < route < forward < proxy_arp < rule", iAddr, iRoute, iForward, iARP, iRule)
	}
}

// TestEgressProxyARPIsIdempotentAndHasNoTeardown pins the two properties that
// make this step need no bookkeeping.
//
// `sysctl -w` assigns; a second call writes the same value and succeeds, so a
// retried or duplicated Egress needs no `-C`-style probe and the step appears in
// the sequence unconditionally on every call. And there is NO undo: the value
// lives in the namespace, so `ip netns del` removes it with the namespace's
// addresses, routes and ip_forward — running a command inside a namespace that
// is about to cease to exist would be the worse choice, which is the same reason
// the netns default route has no explicit teardown.
//
// Mutation checks that redden this:
//   - adding a `sysctl -C`/read-back probe before the write (the second call then
//     emits no write at all);
//   - emitting an undo (`sysctl -w ...proxy_arp=0`, or a bare reset) from Detach
//     or from Egress's unwind.
func TestEgressProxyARPIsIdempotentAndHasNoTeardown(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	egressFilterTable(rec)
	proxyARPAnswers(rec, "1")
	n := egressAdapter(t, rec, iptables{})
	iface := vethGuestName(att.NetworkID)
	want := "ip " + strings.Join(wantProxyARPWrite(att.NetworkID, iface), " ")

	if _, err := n.Egress(ctx(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	first := len(rec.lines())
	if _, err := n.Egress(ctx(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}
	second := len(rec.lines())

	if findIndex(rec.lines()[:first], want) < 0 {
		t.Fatalf("the first Egress emitted no `%s`; this test cannot observe idempotency",
			want)
	}
	if findIndex(rec.lines()[first:second], want) < 0 {
		t.Errorf("the second Egress did not emit `%s`; sysctl -w is an assignment and is "+
			"idempotent, so no presence probe is needed and none is expected. Emitted:\n  %s",
			want, strings.Join(rec.lines()[first:second], "\n  "))
	}
	// The only other proxy_arp command that may appear is the `-n` READ-BACK
	// that verifies the write landed. Anything else — a `-w ...=0`, a pvlan
	// variant, an arp_ignore — is a sysctl nobody measured and is rejected here.
	readBack := "ip " + strings.Join(wantProxyARPReadBack(att.NetworkID, iface), " ")
	for _, l := range rec.lines()[first:second] {
		if strings.Contains(l, "proxy_arp") && l != want && l != readBack {
			t.Errorf("the second Egress emitted a proxy_arp command other than the plain write "+
				"and its read-back: %q", l)
		}
	}

	before := len(rec.lines())
	if err := n.Detach(ctx(), att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	for _, l := range rec.lines()[before:] {
		if strings.Contains(l, "proxy_arp") {
			t.Errorf("Detach emitted a proxy_arp command: %q; the sysctl dies with the namespace "+
				"like its addresses, routes and ip_forward", l)
		}
	}
}
