// Package egress wires one sandbox's outbound path: the veth pair out of the
// namespace, the host route back, forwarding on both hops, proxy ARP in the
// namespace, and the firewall rules that let the traffic leave.
//
// It imports the runner and firewall seams from ports and the address
// derivation from naming; it knows nothing about the root adapter that calls
// it.
package egress

import (
	"context"
	"fmt"

	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/domain/sandbox/model"
)

// Egress is the host-side wiring for sandboxes. It carries the two host seams
// Egress and Detach need — the command runner and the firewall-tool lookup —
// and holds no package-level state.
type Egress struct {
	// Runner executes every command.
	Runner ports.Runner
	// LookPath finds a firewall executable. Required: the caller decides which
	// tools a host has (production passes exec.LookPath, a test pins it).
	LookPath func(name string) (string, error)
}

// Egress implements sandbox.Network's egress step.
//
// WHY EVERY SANDBOX GETS ITS OWN /30. A network namespace is its own IPv4
// address space and its own neighbour table, so an address inside one is not a
// collision with the same address inside another. What does NOT stay separate
// is the HOST side: the route back to the guest subnet lives in the root
// namespace keyed by ADDRESS PREFIX, and so do the FORWARD and nat matches. Two
// sandboxes on one /30 therefore have one route with two candidate devices, and
// the kernel picks one:
//
//	10.0.0.2 dev vh-netns-sb-1 INCOMPLETE
//
// is what that looks like — the reply for a packet that left sb-2 delivered
// into sb-1's veth and dropped, with no counter anywhere to show it. The
// guest-side symptom is `ping 10.0.0.1` working (in-namespace) and
// `ping 192.168.1.1` losing every packet.
//
// So both /30s come from naming.SubnetFor(att.NetworkID()): the TAP segment
// (<n>.0/30, gateway .1, guest .2) and the veth segment (<n>.4/30, namespace
// end .5, host end .6). Every step below reads them from that ONE value.
//
// COLLISION. SubnetFor is a pure hash and cannot see what else is live, so two
// NetworkIDs may land on one slot. That is detected here rather than prevented:
// if the host route this sandbox wants already exists on ANOTHER device, the
// subnet belongs to someone else and Egress returns ErrSubnetCollision naming
// the holding device instead of sharing it. A route already present on THIS
// sandbox's own device is the idempotent retry case and still succeeds.
//
// The NAT and FORWARD matches are per subnet for the same reason the route is:
// one MASQUERADE rule can no longer "serve every sandbox", because with unique
// subnets no single match describes them.
//
// The order is fixed:
//
//  1. `ip link add <vh-> type veth peer name <vg->` — the pair in the host.
//  2. `ip link set <vg-> netns <netns>` — move one end in.
//  3. `ip addr add <hostVethIP>/30 dev <vh->` — address the host end.
//  4. `ip link set <vh-> up`.
//  5. `ip netns exec <netns> ip addr add <netnsVethIP>/30 dev <vg->` — address
//     the netns end, without which the namespace cannot reach its peer at all.
//  6. `ip netns exec <netns> ip link set <vg-> up`.
//  7. `ip netns exec <netns> ip route add default via <hostVethIP>` — the
//     namespace's next hop for everything off-link.
//  8. `ip route add <guestNet> dev <vh->` — the HOST's route back to the
//     guest, so a reply that arrives after masquerading is not dropped. The
//     destination is naming.GuestRoutePrefix(), which is the GUEST's /30 (the one
//     GuestIP is on), not the veth's, and the step names the device so it
//     works with the peer on another subnet.
//  9. `ip netns exec <netns> sysctl -w net.ipv4.ip_forward=1` — forwarding
//     INSIDE the namespace. The sysctl is per namespace, so step 10 below does
//     not cover the first hop, from the TAP to the veth.
//  10. write 1 to /proc/sys/net/ipv4/ip_forward — forwarding on the host, the
//     second hop, from the veth to the uplink.
//  11. `ip netns exec <netns> sysctl -w net.ipv4.conf.<vg->.proxy_arp=1` — the
//     namespace ANSWERS the host's ARP for the guest. ARP is not routed, so
//     the host's question for the guest's address arrives at <vg->, which does
//     not own it; without this the host's neighbour entry stays FAILED and no
//     reply can be addressed. Only the namespace end needs it (the host is the
//     asker on <vh->), and it goes after <vg-> is addressed and before the rule.
//  12. `<tool>` permits <guestNet> through the FORWARD chain, both directions.
//     <guestNet> is the GUEST's /30, the same value as step 8 and step 13: the
//     packet that is forwarded carries the guest's source address, so a match
//     on any other segment is a rule that is never consulted.
//     A host running a container engine has FORWARD policy DROP with the
//     engine's own chains at the top, so without this both the packet and its
//     reply are dropped before POSTROUTING and the NAT rule never matches —
//     measured as `policy DROP 63 packets` with the MASQUERADE counter at 0
//     while every step above was correct.
//  13. `<tool> -A POSTROUTING -s <guestNet> -o <uplink> -j MASQUERADE`, after a
//     `-C` probe so a repeated Egress does not stack a duplicate.
//
// The rule is deliberately installed LAST. A rule installed before forwarding
// is a rule the kernel refuses to consult, and installing it before the device
// exists would leave it pointing at an uplink it was never checked against.
// The route is installed before it for the same reason from the other side: the
// rule is what makes the reply come back, and the route is what lets the host
// deliver it, so a rule without a route turns every reply into a dropped packet.
//
// The FORWARD permission goes between the two: it needs the veth to exist (it
// is wiring this sandbox, not a host-wide policy), and it must be in place
// before the NAT rule can ever be evaluated.
//
// Every step after the first records what it made, so a failure reverses the
// whole set without leaving a veth, a namespace-resident end, a route, or a
// rule.
func (e *Egress) Egress(ctx context.Context, att model.Attachment) (model.Attachment, error) {
	if att.NetworkID() == "" {
		return att, fmt.Errorf("%w: attachment has no network id", ports.ErrEgress)
	}

	tool, err := e.firewallTool()
	if err != nil {
		return att, err
	}
	// Located here, with the firewall tool, so a host missing it fails before a
	// veth or a namespace step exists to unwind. The write itself happens later,
	// in sequence with the routes; only the presence check is early.
	if _, err := e.LookPath("sysctl"); err != nil {
		return att, fmt.Errorf("%w: sysctl is not installed, so IPv4 forwarding cannot be "+
			"enabled inside the sandbox namespace; the sandbox would report healthy and drop "+
			"every packet", ports.ErrEgress)
	}
	up, err := tool.Uplink(ctx, e.run)
	if err != nil {
		return att, fmt.Errorf("%w: %w", ports.ErrEgress, err)
	}

	vh, vg := naming.VethHostName(att.NetworkID()), naming.VethGuestName(att.NetworkID())
	ns := att.NetworkID()
	subnet, err := naming.SubnetFor(ns)
	if err != nil {
		return att, err
	}
	vgIP, routeTo := subnet.NetnsVethIP, naming.GuestRoutePrefix(subnet)

	// The attachment's TAP segment must be the one this sandbox's own id
	// derives. A mismatch means the caller is handing back an attachment from a
	// different sandbox (or from before the per-sandbox subnets existed), and
	// wiring it to the veth subnet this id derives would leave the host with a
	// route to a guest segment that nothing serves.
	if att.IP() != "" && att.IP() != subnet.GuestIP {
		return att, fmt.Errorf("%w: attachment guest address %q is not the one this network "+
			"id derives (%q); refusing to wire it", ports.ErrEgress, att.IP(), subnet.GuestIP)
	}
	att, err = att.WithGuestAddress(subnet.GuestIP, naming.PrefixLen)
	if err != nil {
		return att, fmt.Errorf("%w: record the guest address on the attachment: %w", ports.ErrEgress, err)
	}

	// Each committed step appends its undo, so a failure unwinds exactly what
	// happened and nothing that did not.
	var undo []func()
	unwind := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}

	fail := func(step string, err error) (model.Attachment, error) {
		unwind()
		return att, fmt.Errorf("%w: %s: %w", ports.ErrEgress, step, err)
	}

	if _, err := e.run(ctx, []string{"ip", "link", "add", vh, "type", "veth", "peer", "name", vg}); err != nil {
		return fail("create veth pair", err)
	}
	// From here on the veth exists; every later failure must delete it.
	undo = append(undo, func() {
		// Best effort: the veth may already be gone, and the caller's failure
		// is the one worth reporting.
		_, _ = e.Runner.Run(context.Background(), "ip", "link", "del", vh)
	})

	if _, err := e.run(ctx, []string{"ip", "link", "set", vg, "netns", ns}); err != nil {
		return fail("move veth into namespace", err)
	}
	if _, err := e.run(ctx, []string{"ip", "addr", "add", subnet.HostVethIP + "/" + itoa(vethPrefix), "dev", vh}); err != nil {
		return fail("address the host veth end", err)
	}
	if _, err := e.run(ctx, []string{"ip", "link", "set", vh, "up"}); err != nil {
		return fail("bring the host veth end up", err)
	}
	// The in-namespace end must be ADDRESSED, not merely up. Up with no address
	// gives the namespace no route to its peer, so the guest's off-link packets
	// are dropped by the namespace itself (the fatal first defect).
	if _, err := e.run(ctx, []string{"ip", "netns", "exec", ns, "ip", "addr", "add", vgIP + "/" + itoa(vethPrefix), "dev", vg}); err != nil {
		return fail("address the namespace veth end", err)
	}
	if _, err := e.run(ctx, []string{"ip", "netns", "exec", ns, "ip", "link", "set", vg, "up"}); err != nil {
		return fail("bring the namespace veth end up", err)
	}

	// The namespace's own way out. `ip addr add` above only produces a
	// connected route to the veth /30; every off-link destination (1.1.1.1 and
	// the rest of the internet) still needs a next hop, and the only one in the
	// namespace is the host peer. This is a SECOND independent "Network
	// unreachable" otherwise.
	//
	// It lives in the namespace, so `ip netns del` removes it with everything
	// else; there is deliberately no explicit teardown for it below, and adding
	// one would run a command inside a namespace that is about to cease to
	// exist.
	if _, err := e.run(ctx, []string{"ip", "netns", "exec", ns, "ip", "route", "add", "default", "via", subnet.HostVethIP}); err != nil {
		return fail("add the namespace default route", err)
	}

	// The HOST's way back. A guest packet is masqueraded out of the uplink, the
	// reply arrives at the host, and the host has no route for the guest's /30:
	// the only device that could carry it is this veth, which sits on a
	// different subnet. The reply is dropped and the guest sees "Network
	// unreachable" with every setup step green. The route names the DEVICE, so
	// it works without the peer sharing the guest's subnet.
	//
	// File exists is the desired end state, not a failure: a retried or
	// duplicated Egress must not fail the sandbox over a route it already has.
	// But it is ALSO the answer when the same /30 belongs to another live
	// sandbox (SubnetFor is a hash), and that must not be tolerated — so the
	// route's actual device is read back before "File exists" is accepted.
	if _, err := e.run(ctx, []string{"ip", "route", "add", routeTo, "dev", vh}); err != nil {
		if !isRouteExists(err) {
			return fail("add the host route to the guest subnet", err)
		}
		holder, herr := e.hostRouteDevice(ctx, routeTo)
		if herr != nil {
			return fail("read back the host route to the guest subnet", herr)
		}
		if holder != vh {
			// Nothing was created here yet, so nothing needs unwinding beyond
			// what the steps above made.
			unwind()
			if holder == "" {
				return att, fmt.Errorf("%w: subnet %s is already routed on the host by a "+
					"device the kernel will not name (%s returned no matching route), so this "+
					"sandbox (%s) cannot have it; re-id the sandbox",
					ports.ErrSubnetCollision, routeTo, "ip -4 route show "+routeTo, ns)
			}
			return att, fmt.Errorf("%w: subnet %s is already routed via %s, so sandbox %s "+
				"(which derives the same /30) would share a host route with it and lose every "+
				"reply; re-id the sandbox", ports.ErrSubnetCollision, routeTo, holder, ns)
		}
	}
	undo = append(undo, func() {
		// The route names the device, so it must go before the delete below,
		// which the reverse-order unwind guarantees (this undo was appended
		// after the veth's).
		_, _ = e.Runner.Run(context.Background(), "ip", "route", "del", routeTo, "dev", vh)
	})

	// The NAMESPACE's forwarding. The sysctl is per namespace, so the host-wide
	// write below does not reach the packet before it crosses the veth: the
	// namespace is where it is first forwarded, from the TAP to the peer, and it
	// starts at 0. It goes after the route (there is no next hop to forward to
	// before it) and before the rule (a rule for packets the namespace has
	// already dropped is a rule that never counts).
	if err := e.enableNetnsForwarding(ctx, ns); err != nil {
		return fail("enable IPv4 forwarding inside the namespace", err)
	}

	// Forwarding is host-wide and not restored on teardown: another sandbox,
	// or the operator, may depend on it, and turning it off under a live
	// tenant would be the worse defect.
	if _, err := e.run(ctx, []string{"sh", "-c", "echo 1 > " + ProcSysForward}); err != nil {
		return fail("enable IPv4 forwarding", err)
	}

	// The namespace's ANSWER to the host's ARP. The host routes the guest's /30
	// to the veth and then ARPs for the guest's own address on it; that
	// broadcast is not routed (ARP does not cross routers), so it arrives at
	// vg-*, which does not own the guest's address and, without this, answers
	// nothing — the host's neighbour entry stays FAILED and no reply can be
	// addressed whatever the counters say. Only the namespace end needs it.
	//
	// It goes after the namespace end is up and addressed (there is no segment
	// to proxy for before that) and before the NAT rule (a rule for a sandbox
	// whose replies the host cannot address is the state measured on the live
	// host). `sysctl -w` is idempotent, so no presence probe; the value dies
	// with `ip netns del`, so there is no undo.
	if err := e.enableProxyARP(ctx, ns, vg); err != nil {
		return fail("enable proxy ARP inside the namespace", err)
	}

	// The FILTER half: the packet has to be permitted to be forwarded at all.
	// It goes after the veth and the host route, so the device the traffic
	// arrives on exists and the rules are part of wiring THIS sandbox rather
	// than a host-wide policy someone else owns; and before the masquerade
	// rule, because a NAT rule for a packet the filter table drops is a rule
	// that never matches — the exact state measured on the live host, where
	// FORWARD had policy DROP and had dropped 63 packets while the MASQUERADE
	// counter stayed at 0.
	if err := tool.AddForwardAccept(ctx, e.run, routeTo); err != nil {
		return fail("accept forwarded sandbox traffic", err)
	}
	undo = append(undo, func() {
		// Appended only after AddForwardAccept succeeded, so a failure here is
		// the one that has to be reversed; a partial insert is still reversed
		// by DelForwardAccept, which tolerates a rule that is not there.
		_ = tool.DelForwardAccept(context.Background(), func(ctx context.Context, argv []string) ([]byte, error) {
			return e.Runner.Run(ctx, argv[0], argv[1:]...)
		}, routeTo)
	})

	if err := tool.AddMasquerade(ctx, e.run, routeTo, up); err != nil {
		return fail("add the masquerade rule", err)
	}

	withPeer, err := att.WithHostPeer(vh, subnet.HostVethIP)
	if err != nil {
		return fail("record the host veth on the attachment", err)
	}
	return withPeer, nil
}

// run executes one argv through the runner.
func (e *Egress) run(ctx context.Context, argv []string) ([]byte, error) {
	return ports.Run(e.Runner, ctx, argv)
}
