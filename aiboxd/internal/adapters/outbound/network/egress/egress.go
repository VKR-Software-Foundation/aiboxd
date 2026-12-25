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
	"sync"

	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/domain/sandbox/model"
)

// AttachmentRecorder records the host peer and uplink on the attachment once
// the firewall rules are installed. The zero value on Egress uses the
// attachment's own WithHostPeer and WithUplink; a test can supply a recorder
// whose step fails to exercise the unwind that follows the firewall step.
type AttachmentRecorder interface {
	RecordHostPeer(att model.Attachment, vh, hostVethIP string) (model.Attachment, error)
	RecordUplink(att model.Attachment, uplink string) (model.Attachment, error)
}

// attachmentRecorder is the production AttachmentRecorder: the attachment's
// own methods.
type attachmentRecorder struct{}

func (attachmentRecorder) RecordHostPeer(att model.Attachment, vh, hostVethIP string) (model.Attachment, error) {
	return att.WithHostPeer(vh, hostVethIP)
}

func (attachmentRecorder) RecordUplink(att model.Attachment, uplink string) (model.Attachment, error) {
	return att.WithUplink(uplink)
}

// Egress is the host-side wiring for sandboxes. It carries the two host seams
// Egress and Detach need — the command runner and the firewall-tool lookup —
// and records the uplink each sandbox's MASQUERADE rule was installed on so
// teardown deletes the rule that was actually inserted. That record is
// per-instance state, not package-level, and the zero value is usable.
type Egress struct {
	// Runner executes every command.
	Runner ports.Runner
	// LookPath finds a firewall executable. Required: the caller decides which
	// tools a host has (production passes exec.LookPath, a test pins it).
	LookPath func(name string) (string, error)
	// Recorder records the host peer and uplink on the attachment after the
	// firewall rules are installed. Zero uses the attachment's own
	// WithHostPeer and WithUplink.
	Recorder AttachmentRecorder
	// Firewall pins the firewall tool. Zero asks LookPath, which is what
	// production does; a test uses it to hand over a tool whose return values
	// no real host can produce.
	Firewall ports.FirewallTool
	// FirewallBackend is the operator's `firewall-backend` setting: "iptables",
	// "nft", or "" / "auto" to probe the host. Zero is the probed behaviour, so a
	// caller that never set it gets detection rather than no firewall at all.
	FirewallBackend string

	mu      sync.Mutex
	uplinks map[string]string
}

// recordUplink remembers the host device Egress installed the rule on.
func (e *Egress) recordUplink(networkID, uplink string) {
	if networkID == "" || uplink == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.uplinks == nil {
		e.uplinks = make(map[string]string)
	}
	e.uplinks[networkID] = uplink
}

// recordedUplink returns the device Egress installed the rule on, if this
// instance recorded one.
func (e *Egress) recordedUplink(networkID string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	up, ok := e.uplinks[networkID]
	return up, ok
}

// forgetUplink drops the record after teardown has removed the rules.
func (e *Egress) forgetUplink(networkID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.uplinks, networkID)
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
	if err := validateAttachment(att); err != nil {
		return att, err
	}

	tool, up, err := e.selectTool(ctx)
	if err != nil {
		return att, err
	}

	// Each committed step appends its undo, so a failure unwinds exactly what
	// happened and nothing that did not.
	s := &egressState{e: e, att: att, tool: tool, up: up}
	if err := s.derive(); err != nil {
		return s.att, err
	}

	if err := s.createVeth(ctx); err != nil {
		return s.att, err
	}
	if err := s.addHostRoute(ctx); err != nil {
		return s.att, err
	}
	if err := s.enableForwarding(ctx); err != nil {
		return s.att, err
	}
	if err := s.configureProxyARP(ctx); err != nil {
		return s.att, err
	}
	if err := s.applyFirewall(ctx); err != nil {
		return s.att, err
	}

	recorder := e.Recorder
	if recorder == nil {
		recorder = attachmentRecorder{}
	}
	withPeer, err := recorder.RecordHostPeer(s.att, s.vh, s.subnet.HostVethIP)
	if err != nil {
		return s.att, s.fail("record the host veth on the attachment", err)
	}
	withUplink, err := recorder.RecordUplink(withPeer, s.up)
	if err != nil {
		return s.att, s.fail("record the uplink on the attachment", err)
	}
	return withUplink, nil
}

// run executes one argv through the runner.
func (e *Egress) run(ctx context.Context, argv []string) ([]byte, error) {
	return ports.Run(e.Runner, ctx, argv)
}
