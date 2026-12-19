package network

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// LIMITATION, same as egress_route_test.go: every assertion here is on the ARGV
// Egress emits, through the recorder seam. None of them proves a packet is
// forwarded. They prove the two forwarding writes are issued, into the two
// different places forwarding has to be on; only a boot proves data moves.
//
// The defect class these tests exist for: net.ipv4.ip_forward is PER NETWORK
// NAMESPACE. Enabling it on the host only (what Egress used to do) leaves the
// sandbox's namespace at the kernel default 0. A guest packet arrives on the
// TAP addressed to 1.1.1.1 — not to the namespace itself — so the namespace has
// to forward it, and with ip_forward 0 it drops it. POSTROUTING is never
// reached, which is why its packet counter stayed 0 while the route table was
// completely correct.
//
// WHY THIS IS NOT `sysctl -w` IN A SUBPROCESS BY MISTAKE: scoping is decided by
// the netns of the task that performs the lookup, not by which procfs mount is
// visible. Linux net/sysctl_net.c resolves /proc/sys/net through
// net_ctl_header_lookup(), which returns &current->nsproxy->net_ns->sysctls, and
// fs/proc/proc_sysctl.c calls it on every resolution. iproute2's netns_switch()
// remounts /sys only — never /proc — so the /proc seen under `ip netns exec` is
// the root mount, and a plain redirect still writes the NAMESPACE value there.
// The command uses `sysctl` anyway because its own contract is "operate on the
// current network namespace", and the check below refuses an unwrapped write
// that would silently re-write the root value.

// wantNetnsForwardWrite is the exact argv Egress must emit to enable forwarding
// inside the sandbox namespace: `ip netns exec <ns> sysctl -w
// net.ipv4.ip_forward=1`.
//
// Recorder args exclude the program name (cmd{name, args}), so the fixture is
// the argument list only, matching hasPrefixArgs' shape everywhere else in this
// package.
//
// It is a helper rather than an inline literal so all the assertions below agree
// on ONE spelling; a test that compared against a copy of the literal it is
// testing could not fail when the literal is wrong.
func wantNetnsForwardWrite(ns string) []string {
	return []string{"netns", "exec", ns, "sysctl", "-w", "net.ipv4.ip_forward=1"}
}

// callAt returns the recorded command at index i of lines (egress-relative).
func callAt(t *testing.T, rec *recorder, start, i int) cmd {
	t.Helper()
	calls := rec.calls()
	if start+i < 0 || start+i >= len(calls) {
		t.Fatalf("no recorded command at egress index %d (recorded %d)", i, len(calls)-start)
	}
	return calls[start+i]
}

// TestEgressEnablesForwardingInsideTheNamespace pins the step that was missing.
//
// The host-wide write was already there and is correct: the host forwards the
// packet from the veth to the uplink. But the namespace must forward it FIRST —
// from the TAP to the veth — and that enable is a different sysctl value, in a
// different namespace, which starts at 0.
//
// Mutation checks that redden this:
//   - removing the namespace forwarding step entirely (the defect);
//   - emitting it without the `ip netns exec <ns>` wrapper, so it re-writes the
//     root value a second time and changes nothing;
//   - writing "0", or the interface-scoped
//     net.ipv4.conf.<dev>.forwarding, which is not what the netns-level
//     forward decision reads;
//   - enabling it on the wrong namespace (another sandbox's).
func TestEgressEnablesForwardingInsideTheNamespace(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns := att.NetworkID
	lines := rec.lines()[start:]

	// The namespace prefix is in the MIDDLE of the joined line, so the lookup
	// searches for the whole "... exec <ns> <rest>" run rather than using
	// findIndex's all-substrings form on pieces that would also match an
	// unwrapped host write.
	want := wantNetnsForwardWrite(ns)
	suffix := strings.Join(want[3:], " ")
	iFwd := findIndex(lines, "ip netns exec "+ns+" "+suffix)
	if iFwd < 0 {
		t.Fatalf("Egress never enabled IPv4 forwarding inside namespace %s; the namespace is "+
			"where the guest's packet has to be forwarded from the TAP to the veth, and it "+
			"starts at the kernel default 0 no matter what the host is set to. Emitted:\n  %s",
			ns, strings.Join(lines, "\n  "))
	}

	c := callAt(t, rec, start, iFwd)
	if !hasPrefixArgs(c.args, want...) {
		t.Errorf("namespace forwarding write = %q, want exactly %q as its leading argv "+
			"(args = %q)", c.line(), strings.Join(want, " "), c.args)
	}

	// A plain `sh -c 'echo 1 > /proc/sys/net/ipv4/ip_forward'` DOES land in the
	// namespace (scoping follows the task, not the mount), but nothing in the
	// command says so, and the same argv unwrapped is indistinguishable from
	// the host write. The wrapper is what makes the target explicit.
	if hasPrefixArgs(c.args, "sh", "-c") {
		t.Errorf("namespace forwarding was emitted as a bare shell redirect: %q. It is scoped "+
			"to the namespace only because `ip netns exec` already switched the task; the argv "+
			"does not say that, and the same command outside it sets the host. Use "+
			"`ip netns exec <ns> sysctl -w net.ipv4.ip_forward=1`", c.line())
	}
	if !strings.Contains(c.line(), "=1") {
		t.Errorf("namespace forwarding write = %q, want it to write 1", c.line())
	}
	if strings.Contains(c.line(), ".forwarding") {
		t.Errorf("namespace forwarding write = %q, want the namespace-wide ip_forward, not a "+
			"per-interface conf entry", c.line())
	}
}

// TestEgressForwardsInTheNamespaceAfterTheDefaultRouteAndBeforeTheRule pins the
// POSITION of the new step, by index.
//
// Order is load-bearing and each edge has its own failure:
//   - before the namespace default route, the namespace has a next hop for
//     nothing off-link, so enabling forwarding first enables it for traffic
//     that is still unroutable;
//   - after the masquerade rule, the rule exists while every packet that would
//     have used it was already dropped by the namespace.
//
// The steps are addressed -> routes -> forwarding -> NAT, and this asserts the
// two edges around forwarding, plus that it did not drift out of the namespace
// block.
//
// Mutation checks that redden this:
//   - moving the namespace forwarding step before the namespace default route
//     (the ns-route < ns-forward edge);
//   - moving it after the masquerade rule (the ns-forward < rule edge);
//   - moving either edge alone while keeping the step present — the presence
//     assert is a fixture guard, so this test fails on ORDER, which is why it
//     compares indices;
//   - dropping the host-wide write in favour of the namespace one (the
//     iHostForward < iRule assert).
func TestEgressForwardsInTheNamespaceAfterTheDefaultRouteAndBeforeTheRule(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns := att.NetworkID
	lines := rec.lines()[start:]

	iAddr := findIndex(lines, "ip netns exec "+ns+" ip addr add", "dev", vethGuestName(ns))
	iRoute := findIndex(lines, "ip netns exec "+ns+" ip route add default via "+wantSubnetFor(t, ns).HostVethIP)
	// Suffix lookup for the same reason as the first test: the namespace prefix
	// is in the middle of the line, so a prefix search over the whole line would
	// never match and would report the step as missing.
	nsWrite := wantNetnsForwardWrite(ns)
	iForward := findIndex(lines, "ip netns exec "+ns+" "+strings.Join(nsWrite[3:], " "))
	iHostForward := findIndex(lines, "sh -c", "echo 1 > "+procSysForward)
	iRule := findIndex(lines, "-A POSTROUTING", wantedGuestNetwork(t, "sb-1"))

	for name, idx := range map[string]int{
		"netns address":              iAddr,
		"netns default route":        iRoute,
		"netns forwarding":           iForward,
		"host-wide forwarding write": iHostForward,
		"masquerade rule":            iRule,
	} {
		if idx < 0 {
			t.Fatalf("Egress never emitted the %s; emitted:\n  %s", name,
				strings.Join(lines, "\n  "))
		}
	}

	// The edges this test exists for.
	if !(iRoute < iForward) {
		t.Errorf("netns forwarding (index %d) came at/before the netns default route (index %d); "+
			"the namespace has a next hop for nothing off-link until the route is there", iForward, iRoute)
	}
	if !(iForward < iRule) {
		t.Errorf("netns forwarding (index %d) came at/after the masquerade rule (index %d); the "+
			"rule would exist while every packet it was meant to NAT was already dropped inside "+
			"the namespace", iForward, iRule)
	}

	// The whole sequence, so a step that moves two places at once is still
	// caught: addresses -> routes -> forwarding -> NAT.
	if !(iAddr < iRoute && iRoute < iForward && iForward < iRule) {
		t.Errorf("order addr=%d route=%d forward=%d rule=%d, want addr < route < forward < rule",
			iAddr, iRoute, iForward, iRule)
	}

	// The host-wide write must survive: the host also forwards, from the veth
	// to the uplink. Dropping it in favour of the namespace write fixes one
	// drop and creates another.
	if !(iHostForward < iRule) {
		t.Errorf("host-wide forwarding write (index %d) came at/after the masquerade rule (%d)",
			iHostForward, iRule)
	}
	if iHostForward == iForward {
		t.Errorf("the host-wide and the namespace forwarding writes are the same command (%d); "+
			"one of the two hops is then still unforwarded", iForward)
	}
}

// TestEgressEnablesForwardingInBothPlaces pins that this is ADDITION, not
// replacement.
//
// The two writes are for two different forwards: the namespace forwards from
// the TAP to the veth, the host forwards from the veth to the uplink. Each is
// correct only alongside the other, so a change that swaps one for the other
// must fail rather than look like a cleanup.
//
// Mutation checks that redden this:
//   - dropping the root `ip netns exec` prefix from the namespace write — the
//     lookup below is anchored on the wrapper, so the step reads as gone (and in
//     production it re-writes the host value);
//   - dropping the `ip netns exec` prefix AND keeping the argv order, which is
//     what the host check catches instead;
//   - removing either write, so only one hop is enabled.
func TestEgressEnablesForwardingInBothPlaces(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns := att.NetworkID
	lines := rec.lines()[start:]

	nsWrite := wantNetnsForwardWrite(ns)
	iHost := findIndex(lines, "sh -c", "echo 1 > "+procSysForward)
	iNS := findIndex(lines, "ip netns exec "+ns+" "+strings.Join(nsWrite[3:], " "))
	if iHost < 0 {
		t.Fatalf("the host-wide forwarding write is gone; the host must forward from the veth "+
			"to the uplink as well. Emitted:\n  %s", strings.Join(lines, "\n  "))
	}
	if iNS < 0 {
		t.Fatalf("the namespace forwarding write is gone; the namespace must forward from the "+
			"TAP to the veth. Emitted:\n  %s", strings.Join(lines, "\n  "))
	}

	host := callAt(t, rec, start, iHost)
	if host.name == "ip" && hasPrefixArgs(host.args, "netns", "exec") {
		t.Errorf("the host-wide forwarding write runs inside a namespace: %q; the host hop "+
			"would then stay disabled", host.line())
	}
	nsCall := callAt(t, rec, start, iNS)
	if !(nsCall.name == "ip" && hasPrefixArgs(nsCall.args, "netns", "exec", ns)) {
		t.Errorf("the namespace forwarding write does not name namespace %s: %q", ns, nsCall.line())
	}

	// Two writes, not one command doing both: a single `ip netns exec` cannot
	// set the root value, so one of the two hops would go unfixed.
	writes := 0
	for _, l := range lines {
		if strings.Contains(l, "ip_forward") {
			writes++
		}
	}
	if writes < 2 {
		t.Errorf("only %d forwarding write(s) emitted; forwarding is per namespace, so the host "+
			"and the sandbox namespace need one each:\n  %s", writes,
			strings.Join(lines, "\n  "))
	}
}

// TestEgressFailToEnableNamespaceForwardingIsTyped pins the failure path.
//
// A namespace whose forwarding could not be enabled produces a sandbox that
// reports healthy and drops every packet, exactly the defect being fixed. It
// must fail the create instead — as ErrEgress, before the masquerade rule is
// installed — and unwind the veth it already made.
//
// Mutation checks that redden this:
//   - ignoring the error from the sysctl step (the create would succeed);
//   - returning a bare error that does not unwrap to ErrEgress;
//   - omitting the veth from the unwind on this path;
//   - installing the masquerade rule before the sysctl, so the failure comes
//     after the rule instead of before it.
func TestEgressFailToEnableNamespaceForwardingIsTyped(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	before := len(rec.lines())

	n := egressAdapter(t, rec, iptables{})
	inner := rec.respond
	rec.respond = func(c cmd, i int) ([]byte, error) {
		if out, err := inner(c, i); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "netns", "exec", att.NetworkID, "sysctl") {
			return nil, errors.New("sysctl: permission denied on key \"net.ipv4.ip_forward\"")
		}
		return nil, errNoOpinion
	}

	_, err := n.Egress(context.Background(), att)
	if err == nil {
		t.Fatal("Egress returned nil after the namespace forwarding write failed; the sandbox " +
			"would report healthy and drop every packet")
	}
	if !errors.Is(err, ErrEgress) {
		t.Errorf("Egress with a failed namespace forwarding write = %v, want it to unwrap to "+
			"ErrEgress", err)
	}
	// "inside the namespace" is what discriminates this from any other ErrEgress
	// on the path: only this step wraps that phrase, so the create did not fail
	// somewhere else and leave the forwarding untried.
	if !strings.Contains(err.Error(), "inside the namespace") {
		t.Errorf("error %q does not name the step that failed (want it to name forwarding "+
			"inside the namespace)", err)
	}

	after := rec.lines()[before:]
	joined := strings.Join(after, "\n")
	if findIndex(after, "ip link del "+vethHostName(att.NetworkID)) < 0 {
		t.Errorf("a failed Egress left the veth %s behind:\n  %s", vethHostName(att.NetworkID), joined)
	}
	if findIndex(after, "-A POSTROUTING") >= 0 {
		t.Errorf("the masquerade rule was installed after the forwarding write failed; NAT for a "+
			"namespace that drops the packets is worse than no NAT:\n  %s", joined)
	}
}

// TestEgressWithNoSysctlIsATypedError pins the tool-presence check.
//
// Enabling forwarding is the step whose failure is invisible: a host without
// `sysctl` would otherwise look like a sandbox that forwards and drops. It is
// checked with LookPath before the host is touched, like the firewall tool, and
// this is what the error must name.
//
// Mutation checks that redden this:
//   - removing the LookPath check, so the missing binary becomes a r.Run call
//     and the create proceeds on a namespace that will never forward;
//   - relying on `sysctl` being on PATH without checking it, which is the same
//     mutation with a comment on it;
//   - naming only iptables/nft in the error, which sends the operator after the
//     wrong package.
func TestEgressWithNoSysctlIsATypedError(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	n := newAdapter(t, rec, func(c *Config) {
		c.LookPath = func(name string) (string, error) {
			if name == "sysctl" {
				return "", errors.New("not found")
			}
			return "/usr/sbin/" + name, nil
		}
	})
	before := len(rec.lines())

	_, err := n.Egress(context.Background(), att)
	if err == nil {
		t.Fatal("Egress returned nil with no sysctl installed; the namespace forward would never " +
			"be enabled and every packet would be dropped, silently")
	}
	if !errors.Is(err, ErrEgress) {
		t.Errorf("Egress with no sysctl = %v, want it to unwrap to ErrEgress", err)
	}
	if !strings.Contains(err.Error(), "sysctl") {
		t.Errorf("error %q does not name the missing sysctl", err)
	}
	if got := rec.lines()[before:]; len(got) != 0 {
		t.Errorf("Egress touched the host before failing on the missing sysctl:\n  %s",
			strings.Join(got, "\n  "))
	}
}
