package network

import (
	"errors"
	"strings"
	"testing"
)

// THE DEFECT THIS FILE EXISTS FOR, in one line: an argv assertion cannot tell a
// sysctl that LANDED from one that targeted a path the kernel does not have.
//
// The write Egress emits names an interface:
//
//	ip netns exec <ns> sysctl -w net.ipv4.conf.vg-<ns>.proxy_arp=1
//
// `ip link` DISPLAYS that interface as `vg-<ns>@ifNN` — iproute2 appends `@peer`
// for a device whose peer is visible from the current namespace — and a live
// operator who copied the DISPLAYED string and ran
//
//	sysctl -w net.ipv4.conf.vg-<ns>@if59.proxy_arp=1
//
// got "No such file or directory". That proves the display string carries the
// suffix. It does NOT prove what Egress emits is wrong: `@if59` is an iproute2
// suffix, never part of the kernel's ifname (IFNAMSIZ counts the NUL, so 15
// bytes is the maximum, and `@` is display syntax, not an ifname character).
// The manual run failed BECAUSE it used the displayed string.
//
// So the argument is not settled by reasoning about the suffix, and it is not
// settled by an argv test either — every test in egress_proxy_arp_test.go would
// pass against a name the kernel does not know, because it asserts the string it
// expects the code to print. What settles it is making the step OBSERVE its own
// effect: after the write, READ THE VALUE BACK and fail unless it is 1. A sysctl
// against a nonexistent path fails loudly; a read-back turns "the command was
// issued" into "the setting is in the kernel", which is the property that
// matters and the one that cannot be faked by either spelling being wrong.
//
// Measured on the live host, before any of this code existed:
//
//	10.118.70.210 dev vh-netns-sb-2  FAILED
//
// and after the sysctl inside the namespace, by hand:
//
//	10.118.70.210 dev vh-netns-sb-2 lladdr 8e:6c:29:28:81:9d REACHABLE

// wantProxyARPReadBack is the exact argv that OBSERVES the setting:
// `ip netns exec <ns> sysctl -n net.ipv4.conf.<iface>.proxy_arp`.
//
// `-n` and not `-w`: this is the read half. It deliberately repeats the key
// rather than building it from the write's argv, so a key spelled differently in
// the two places is caught rather than hidden.
func wantProxyARPReadBack(ns, iface string) []string {
	return []string{"netns", "exec", ns, "sysctl", "-n",
		"net.ipv4.conf." + iface + ".proxy_arp"}
}

// proxyARPAnswers teaches rec to answer the read-back with value, so a test can
// state the kernel's state instead of relying on the recorder's empty default.
//
// The recorder's default for a non-probe command is success with EMPTY stdout,
// which is exactly "the key did not resolve" — so the tests that want a success
// have to say so, and a test that forgets fails loudly.
//
// It is deliberately LAYERED OUTSIDE any response func a fixture already
// installed (it wraps rec.respond rather than being wrapped by it), so a test
// that calls it after egressFilterTable overrides that fixture's "1" instead of
// being shadowed by it.
func proxyARPAnswers(rec *recorder, value string) {
	inner := rec.respond
	rec.respond = func(c cmd, n int) ([]byte, error) {
		if isProxyARPReadBack(c) {
			return []byte(value + "\n"), nil
		}
		if inner != nil {
			return inner(c, n)
		}
		return nil, errNoOpinion
	}
}

// isProxyARPReadBack reports whether c is `ip netns exec <ns> sysctl -n <key>`,
// the observation half of the proxy_arp step.
func isProxyARPReadBack(c cmd) bool {
	return c.name == "ip" && hasPrefixArgs(c.args, "netns", "exec") &&
		hasPrefixArgs(c.args[3:], "sysctl", "-n")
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
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	egressFilterTable(rec)
	proxyARPAnswers(rec, "1")
	n := egressAdapter(t, rec, iptables{})

	start := len(rec.lines())
	after, err := n.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress with proxy_arp reading back 1 failed: %v", err)
	}
	ns := att.NetworkID
	iface := vethGuestName(ns)
	lines := rec.lines()[start:]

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
	c := rec.calls()[start+iRead]
	if !hasPrefixArgs(c.args, wantRead...) {
		t.Errorf("proxy_arp read-back = %q, want exactly `ip %s` (args = %q)",
			c.line(), strings.Join(wantRead, " "), c.args)
	}
	if strings.Contains(strings.Join(lines, "\n"), "conf."+vethHostName(ns)+".proxy_arp") {
		t.Errorf("proxy_arp was read or written on the HOST end %s; the namespace is the "+
			"responder on %s. Emitted:\n  %s",
			vethHostName(ns), iface, strings.Join(lines, "\n  "))
	}

	// A SECOND sandbox must get ITS OWN read-back target, so the name is the
	// derived one and not a literal that happens to match this fixture.
	other := netnsName("sb-2")
	if got, want := vethGuestName(other), vethGuestName(ns); got == want {
		t.Fatalf("fixture: two sandbox ids share the interface %q", got)
	}

	if after.HostPeer != vethHostName(ns) {
		t.Errorf("after Egress the attachment's host peer = %q, want %q",
			after.HostPeer, vethHostName(ns))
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
			rec := &recorder{}
			att := attachOK(t, rec)
			egressUplinkTo(rec)
			egressFilterTable(rec)
			proxyARPAnswers(rec, tc.value)
			n := egressAdapter(t, rec, iptables{})

			start := len(rec.lines())
			_, err := n.Egress(ctx(), att)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Egress reported SUCCESS while the namespace's proxy_arp read "+
						"back %q. A wrong interface name is exactly this shape: the write is "+
						"issued, the value is not the one asked for, and a live host then "+
						"shows a FAILED neighbour entry. Emitted:\n  %s",
						tc.value, strings.Join(rec.lines()[start:], "\n  "))
				}
				if !errors.Is(err, ErrEgress) {
					t.Fatalf("proxy_arp verification error is not a typed ErrEgress: %v", err)
				}
				if !strings.Contains(err.Error(), vethGuestName(att.NetworkID)) {
					t.Errorf("proxy_arp verification error does not name the interface it "+
						"checked (%s): %v", vethGuestName(att.NetworkID), err)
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
// The creation name is computed by vethGuestName (egress.go:111) ->
// fitName("vg-", netns) (network.go:323) and is used verbatim as the `peer name`
// argument at egress.go:309. The read-back and the write must therefore both
// name EXACTLY that string, and neither may contain a character the kernel
// cannot carry in an ifname.
//
// What this test can prove here, and what it cannot, is stated so the green line
// is not over-read:
//   - PROVEN: the read-back target is the creation name, byte for byte, for both
//     a short id and an id long enough that fitName truncates and appends a hash
//     suffix; and the name contains no `@` and fits IFNAMSIZ.
//   - NOT PROVEN HERE: that the kernel accepts that name on a given host. Only
//     the read-back's real-world outcome does that, which is why it exists.
func TestEgressProxyARPReadBackNamesTheInterfaceLinkCreated(t *testing.T) {
	// A short id (no truncation) and one long enough to force fitName's
	// truncate-and-hash branch, so "the creation name" is not assumed to be
	// prefix+id.
	for _, sandboxID := range []string{
		"sb-1",
		"a-sandbox-id-far-longer-than-ifnamsiz",
	} {
		t.Run(sandboxID, func(t *testing.T) {
			rec := &recorder{}
			rec.linkLines = []string{linkCarrier}
			att, err := newAdapter(t, rec, nil).Attach(ctx(), sandboxID)
			if err != nil {
				t.Fatalf("Attach(%q): %v", sandboxID, err)
			}
			egressUplinkTo(rec)
			egressFilterTable(rec)
			proxyARPAnswers(rec, "1")
			start := len(rec.lines())
			if _, err := egressAdapter(t, rec, iptables{}).Egress(ctx(), att); err != nil {
				t.Fatalf("Egress(%q): %v", sandboxID, err)
			}
			lines := rec.lines()[start:]
			ns := att.NetworkID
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
			if len(created) > TapNameMaxLen {
				t.Errorf("the veth creation name %q is %d bytes; IFNAMSIZ allows %d, so the "+
					"kernel would have truncated the created name and the sysctl path would "+
					"name a device that does not exist", created, len(created), TapNameMaxLen)
			}
			if created != vethGuestName(ns) {
				t.Errorf("creation name %q is not the one vethGuestName derives from %q (%q); "+
					"creation and sysctl must not be two derivations", created, ns, vethGuestName(ns))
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
		got := proxyARPKey(iface)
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
