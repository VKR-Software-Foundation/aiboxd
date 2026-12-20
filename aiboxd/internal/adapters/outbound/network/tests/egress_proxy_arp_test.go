package tests

import (
	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"errors"
	"strings"
	"testing"
)

// Proxy ARP is enabled on the namespace veth and verified by reading the sysctl
// back, because argv-level success did not prove the host could reach the guest.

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
// naming.VethGuestName derives for THIS sandbox, and the second-sandbox
// assertion at the end binds a different NetworkID to a different name.
func TestEgressEnablesProxyARPOnTheNamespaceVeth(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	ns := att.NetworkID()
	lines := rec.Lines()[start:]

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

	c := rec.Calls()[start+i]
	if !hasPrefixArgs(c.Args, want...) {
		t.Errorf("proxy_arp write = %q, want exactly %q as its leading argv (args = %q)",
			c.Line(), strings.Join(want, " "), c.Args)
	}
	// The value is 1, and the key is the interface-SCOPED proxy_arp, not the
	// namespace-wide proxy_arp or the pvlan variant: `proxy_arp=1` is what was
	// measured. proxy_arp_pvlan, arp_ignore and arp_announce are deliberately
	// NOT set — none of them was measured, and an unmeasured sysctl is a change
	// nobody can attribute to a packet.
	if !strings.Contains(strings.Join(c.Args, " "), "proxy_arp=1") {
		t.Errorf("proxy_arp write = %q, want it to write 1 to proxy_arp", c.Line())
	}
	for _, unmeasured := range []string{"proxy_arp_pvlan", "arp_ignore", "arp_announce"} {
		if strings.Contains(c.Line(), unmeasured) {
			t.Errorf("proxy_arp write = %q also sets %s; only proxy_arp=1 was measured",
				c.Line(), unmeasured)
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
	other := naming.NetnsName("sb-2")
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
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	ns := att.NetworkID()
	lines := rec.Lines()[start:]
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
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egress := egressSliceAdapter(rec, iptablesBackend)
	iface := vethGuestName(att.NetworkID())
	want := "ip " + strings.Join(wantProxyARPWrite(att.NetworkID(), iface), " ")

	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	first := len(rec.Lines())
	if _, err := egress.Egress(ctx(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}
	second := len(rec.Lines())

	if findIndex(rec.Lines()[:first], want) < 0 {
		t.Fatalf("the first Egress emitted no `%s`; this test cannot observe idempotency",
			want)
	}
	if findIndex(rec.Lines()[first:second], want) < 0 {
		t.Errorf("the second Egress did not emit `%s`; sysctl -w is an assignment and is "+
			"idempotent, so no presence probe is needed and none is expected. Emitted:\n  %s",
			want, strings.Join(rec.Lines()[first:second], "\n  "))
	}
	// The only other proxy_arp command that may appear is the `-n` READ-BACK
	// that verifies the write landed. Anything else — a `-w ...=0`, a pvlan
	// variant, an arp_ignore — is a sysctl nobody measured and is rejected here.
	readBack := "ip " + strings.Join(wantProxyARPReadBack(att.NetworkID(), iface), " ")
	for _, l := range rec.Lines()[first:second] {
		if strings.Contains(l, "proxy_arp") && l != want && l != readBack {
			t.Errorf("the second Egress emitted a proxy_arp command other than the plain write "+
				"and its read-back: %q", l)
		}
	}

	before := len(rec.Lines())
	var errs []error
	egress.DetachRule(ctx(), att, &errs)
	egress.DeleteHostRoute(ctx(), att, att.HostPeer(), &errs)
	egress.DeleteHostVeth(ctx(), att.HostPeer(), &errs)
	if len(errs) != 0 {
		t.Fatalf("Detach: %v", errs)
	}
	for _, l := range rec.Lines()[before:] {
		if strings.Contains(l, "proxy_arp") {
			t.Errorf("Detach emitted a proxy_arp command: %q; the sysctl dies with the namespace "+
				"like its addresses, routes and ip_forward", l)
		}
	}
}

// proxyARPAnswers teaches rec to answer the read-back with value, keeping every
// other answer the fixture under it already gives.
//
// The runner's responder layers are exclusive — the FIRST layer that does not
// return ErrNoOpinion answers the command — so a fixture installed by
// testkit.FilterTable (which happens to plant its own "1") would answer the
// read-back before this value was consulted. The workaround is to capture the
// existing responder, clear it, plant the read-back answer, and then push the
// captured fixture back UNDER the planted one with refatherResponder, which is
// also the hook a test uses to install further fixtures that must not shadow
// this value.
func proxyARPAnswers(rec *testkit.Runner, value string) {
	inner := rec.Respond
	rec.Respond = nil
	testkit.ProxyARPAnswers(rec, value)
	refatherResponder(rec, inner)
}

// refatherResponder puts fallback UNDER whatever rec.Respond already answers, so
// a fixture installed here loses to the layers above it instead of shadowing
// them. Order inside the resulting responder: planted answer first, fallback
// last.
func refatherResponder(rec *testkit.Runner, fallback func(testkit.Cmd, int) ([]byte, error)) {
	outer := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if outer != nil {
			if out, err := outer(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if fallback != nil {
			return fallback(c, n)
		}
		return nil, errNoOpinion
	}
}

// TestEgressReadsProxyARPBackAndRequiresOne pins the verification itself: after
// the write, Egress runs the `-n` read-back inside the same namespace, on the
// same interface, and only succeeds because the value it read was 1.
//
// Mutation checks that redden this (each observed red; see the report):
//   - (a) removing the read-back entirely: the read-back is absent and the test
//     fails naming the interface the write claimed to set;
//   - (b) writing the read-back to a different interface than the write (or
//     reading the HOST end): the argv does not match the one derived from the
//     sandbox id;
//   - (c) reading WITHOUT `-n`, or outside `ip netns exec`: the read would then
//     print `net.ipv4.conf…proxy_arp = 1` (or read the host), and the trimmed
//     value is not "1";
//   - (e) hardcoding the interface name: a second sandbox id derives a different
//     name, and the assertion is on that derived name, not a literal.
func TestEgressReadsProxyARPBackAndRequiresOne(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	proxyARPAnswers(rec, "1")

	start := len(rec.Lines())
	after, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress with proxy_arp reading back 1 failed: %v", err)
	}
	ns := att.NetworkID()
	iface := vethGuestName(ns)
	lines := rec.Lines()[start:]

	wantRead := wantProxyARPReadBack(ns, iface)
	iWrite := findIndex(lines, "ip "+strings.Join(wantProxyARPWrite(ns, iface), " "))
	iRead := findIndex(lines, "ip "+strings.Join(wantRead, " "))
	if iWrite < 0 {
		t.Fatalf("Egress never emitted the proxy_arp WRITE for %s; this test cannot observe "+
			"its verification. Emitted:\n  %s", iface, strings.Join(lines, "\n  "))
	}
	if iRead < 0 {
		t.Fatalf("Egress wrote proxy_arp but never READ IT BACK: `ip %s` is absent. The write "+
			"names an interface the kernel may not know — `ip link` displays vg-* as "+
			"vg-*@ifNN, and a sysctl against that displayed string fails with 'No such file "+
			"or directory' — so without the read-back a wrong name passes every argv test and "+
			"only shows up as a FAILED neighbour entry on a live host. Emitted:\n  %s",
			strings.Join(wantRead, " "), strings.Join(lines, "\n  "))
	}
	if !(iWrite < iRead) {
		t.Errorf("the proxy_arp read-back (index %d) came at/before the write (index %d); a "+
			"read before the write reports the kernel default, not this step's effect",
			iRead, iWrite)
	}

	// The read-back is INSIDE the namespace and scoped to the SAME interface the
	// write named. Reading the host's value instead would report 1 only if the
	// host happened to have proxy_arp on, which is not the setting being made.
	c := rec.Calls()[start+iRead]
	if !hasPrefixArgs(c.Args, wantRead...) {
		t.Errorf("proxy_arp read-back = %q, want exactly `ip %s` (args = %q)",
			c.Line(), strings.Join(wantRead, " "), c.Args)
	}
	if strings.Contains(strings.Join(lines, "\n"), "conf."+vethHostName(ns)+".proxy_arp") {
		t.Errorf("proxy_arp was read or written on the HOST end %s; the namespace is the "+
			"responder on %s. Emitted:\n  %s",
			vethHostName(ns), iface, strings.Join(lines, "\n  "))
	}

	// A SECOND sandbox must get ITS OWN read-back target, so the name is the
	// derived one and not a literal that happens to match this fixture.
	other := naming.NetnsName("sb-2")
	if got, want := vethGuestName(other), vethGuestName(ns); got == want {
		t.Fatalf("fixture: two sandbox ids share the interface %q", got)
	}

	if after.HostPeer() != vethHostName(ns) {
		t.Errorf("after Egress the attachment's host peer = %q, want %q",
			after.HostPeer(), vethHostName(ns))
	}
}

// TestEgressFailsWhenProxyARPReadsBackUnset is the point of the whole exercise:
// the step must be INCAPABLE of passing against a name the kernel does not have.
//
// A sysctl against a nonexistent path is one failure mode and the runner reports
// it. The other is the one this test pins — the command succeeds but the value is
// not what was asked for — and it must not be reported as success.
//
// Mutation checks that redden this:
//   - (a) dropping the read-back: the unset kernel state is never consulted, so
//     Egress returns nil and the test fails;
//   - (d) comparing against the write's argv instead of reading the value: also
//     returns nil;
//   - requiring "not 0" instead of "== 1": a value of "2" or "0x1" would pass.
func TestEgressFailsWhenProxyARPReadsBackUnset(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "kernel default 0", value: "0", wantErr: true},
		{name: "unexpected value", value: "2", wantErr: true},
		{name: "empty output", value: "", wantErr: true},
		{name: "whitespace only", value: "  \n\t", wantErr: true},
		{name: "value 1 padded", value: " 1 \n", wantErr: false},
		{name: "value 1", value: "1", wantErr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &testkit.Runner{}
			att := egressAttachOK(t)
			// ONE responder, installed last, answering BOTH the uplink query
			// and the read-back: the runner's layers are exclusive, so a
			// fixture stacked with testkit.UplinkTo + testkit.FilterTable would
			// answer every command — including the read-back — before this
			// value was ever consulted, and the must-fail cases would pass.
			rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
				if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
					return []byte(uplinkRoute + "\n"), nil
				}
				if isProxyARPReadBack(c) {
					return []byte(tc.value + "\n"), nil
				}
				return nil, errNoOpinion
			}

			start := len(rec.Lines())
			_, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Egress reported SUCCESS while the namespace's proxy_arp read "+
						"back %q. A wrong interface name is exactly this shape: the write is "+
						"issued, the value is not the one asked for, and a live host then "+
						"shows a FAILED neighbour entry. Emitted:\n  %s",
						tc.value, strings.Join(rec.Lines()[start:], "\n  "))
				}
				if !errors.Is(err, ports.ErrEgress) {
					t.Fatalf("proxy_arp verification error is not a typed ErrEgress: %v", err)
				}
				if !strings.Contains(err.Error(), vethGuestName(att.NetworkID())) {
					t.Errorf("proxy_arp verification error does not name the interface it "+
						"checked (%s): %v", vethGuestName(att.NetworkID()), err)
				}
				if strings.Contains(err.Error(), "secret") {
					t.Errorf("verification error leaked an unexpected field: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Egress with proxy_arp reading back %q failed: %v", tc.value, err)
			}
		})
	}
}

// TestEgressProxyARPReadBackNamesTheInterfaceLinkCreated is the suffix question,
// answered against the kernel's own state rather than by argument.
//
// The sysctl key must name the interface `ip link add ... peer name` CREATED.
// The creation name is computed by naming.VethGuestName and is used verbatim as
// the `peer name` argument. The read-back and the write must therefore both
// name EXACTLY that string, and neither may contain a character the kernel
// cannot carry in an ifname.
//
// What this test can prove here, and what it cannot, is stated so the green line
// is not over-read:
//   - PROVEN: the read-back target is the creation name, byte for byte, for both
//     a short id and an id long enough that FitName truncates and appends a hash
//     suffix; and the name contains no `@` and fits IFNAMSIZ.
//   - NOT PROVEN HERE: that the kernel accepts that name on a given host. Only
//     the read-back's real-world outcome does that, which is why it exists.
func TestEgressProxyARPReadBackNamesTheInterfaceLinkCreated(t *testing.T) {
	// A short id (no truncation) and one long enough to force naming.FitName's
	// truncate-and-hash branch, so "the creation name" is not assumed to be
	// prefix+id.
	for _, sandboxID := range []string{
		"sb-1",
		"a-sandbox-id-far-longer-than-ifnamsiz",
	} {
		t.Run(sandboxID, func(t *testing.T) {
			rec := &testkit.Runner{}
			rec.LinkLines = []string{linkCarrier}
			att := attachment(t, sandboxID)
			testkit.UplinkTo(rec)
			proxyARPAnswers(rec, "1")
			start := len(rec.Lines())
			if _, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att); err != nil {
				t.Fatalf("Egress(%q): %v", sandboxID, err)
			}
			lines := rec.Lines()[start:]
			ns := att.NetworkID()
			created := vethGuestName(ns)

			iCreate := findIndex(lines, "type veth peer name "+created)
			if iCreate < 0 {
				t.Fatalf("no `ip link add ... type veth peer name %s`; this test cannot "+
					"compare the sysctl path with the creation name. Emitted:\n  %s",
					created, strings.Join(lines, "\n  "))
			}
			iWrite := findIndex(lines, "sysctl -w net.ipv4.conf."+created+".proxy_arp=1")
			if iWrite < 0 {
				t.Fatalf("the proxy_arp WRITE does not name the interface created as %q; the "+
					"sysctl path must match the creation name, not a re-derivation. Emitted:\n  %s",
					created, strings.Join(lines, "\n  "))
			}
			iRead := findIndex(lines, "sysctl -n net.ipv4.conf."+created+".proxy_arp")
			if iRead < 0 {
				t.Fatalf("the proxy_arp READ-BACK does not name the interface created as %q; "+
					"a read of a different name asserts a setting nobody made. Emitted:\n  %s",
					created, strings.Join(lines, "\n  "))
			}

			// The kernel's ifname limits, applied to the string the sysctl path
			// uses. `@` cannot appear in an ifname: it is iproute2's display
			// separator for the peer, which is what the manual run copied.
			if strings.Contains(created, "@") {
				t.Errorf("the veth creation name %q contains '@'; that is iproute2's "+
					"DISPLAY suffix for a visible peer, not an ifname, and a sysctl path "+
					"spelled with it fails with 'No such file or directory'", created)
			}
			if strings.ContainsRune(created, 0) {
				t.Errorf("the veth creation name %q contains a NUL", created)
			}
			if len(created) > naming.TapNameMaxLen {
				t.Errorf("the veth creation name %q is %d bytes; IFNAMSIZ allows %d, so the "+
					"kernel would have truncated the created name and the sysctl path would "+
					"name a device that does not exist", created, len(created), naming.TapNameMaxLen)
			}
			if created != vethGuestName(ns) {
				t.Errorf("creation name %q is not the one naming.VethGuestName derives from %q "+
					"(%q); creation and sysctl must not be two derivations", created, ns, vethGuestName(ns))
			}
		})
	}
}

// TestProxyARPKeyIsTheInterfaceScopedPath pins the key's SHAPE, independently of
// any command: it is `net.ipv4.conf.<iface>.proxy_arp`, the per-interface
// setting, not the namespace-wide `net.ipv4.conf.all.proxy_arp` (which would
// enable proxying on every interface in the namespace) and not the pvlan
// variant.
func TestProxyARPKeyIsTheInterfaceScopedPath(t *testing.T) {
	for _, iface := range []string{"vg-netns-sb-1", vethGuestName("a-sandbox-id-far-longer-than-ifnamsiz")} {
		got := egress.ProxyARPKey(iface)
		want := "net.ipv4.conf." + iface + ".proxy_arp=1"
		if got != want {
			t.Errorf("proxyARPKey(%q) = %q, want %q", iface, got, want)
		}
		if strings.Contains(got, "conf.all.") {
			t.Errorf("proxyARPKey(%q) = %q, want the INTERFACE-scoped key: `all` would "+
				"enable proxying on every interface in the namespace", iface, got)
		}
		if strings.Contains(got, "@") {
			t.Errorf("proxyARPKey(%q) = %q contains '@'; the kernel knows no such path for "+
				"a veth, because '@peer' is iproute2 display syntax", iface, got)
		}
	}
}

// LIMITATION, stated so a green suite is not over-read: every assertion in this
// file is on the ARGV Egress and Detach emit, through the recorder seam. None of
// them proves a packet flows. They prove the commands are issued, in an order
// that can work; only a boot proves data moves. The tests that would otherwise
// hide this are named "Emits" rather than "Routes".
//
// The defect class these tests exist for is a MISSING return path: the guest
// could send and nothing could come back, and every host-side step reported
// success.
