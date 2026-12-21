package egress

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/domain/sandbox/model"
)

// cleanupTimeout bounds each undo command, detached from the caller's context
// so a cancelled request still reverses what it created.
const cleanupTimeout = 30 * time.Second

// egressState is the mutable state of one Egress call: the attachment being
// wired, the selected firewall tool and uplink, the derived names and subnet,
// and the undo stack that reverses what was committed.
type egressState struct {
	e       *Egress
	att     model.Attachment
	tool    ports.FirewallTool
	up      string
	ns      string
	vh      string
	vg      string
	subnet  naming.Subnet
	vgIP    string
	routeTo string
	undo    []func() error
}

// validateAttachment refuses an attachment that names no network.
func validateAttachment(att model.Attachment) error {
	if att.NetworkID() == "" {
		return fmt.Errorf("%w: attachment has no network id", ports.ErrEgress)
	}
	return nil
}

// selectTool picks the NAT implementation, checks for sysctl, and reads the
// uplink. It runs before anything on the host is touched.
func (e *Egress) selectTool(ctx context.Context) (ports.FirewallTool, string, error) {
	tool, err := e.firewallTool()
	if err != nil {
		return nil, "", err
	}
	// Located here, with the firewall tool, so a host missing it fails before a
	// veth or a namespace step exists to unwind. The write itself happens later,
	// in sequence with the routes; only the presence check is early.
	if _, err := e.LookPath("sysctl"); err != nil {
		return nil, "", fmt.Errorf("%w: sysctl is not installed, so IPv4 forwarding cannot be "+
			"enabled inside the sandbox namespace; the sandbox would report healthy and drop "+
			"every packet", ports.ErrEgress)
	}
	up, err := tool.Uplink(ctx, e.run)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ports.ErrEgress, err)
	}
	return tool, up, nil
}

// derive resolves the veth names and the subnet, and records the derived guest
// address on the attachment.
func (s *egressState) derive() error {
	s.vh, s.vg = naming.VethHostName(s.att.NetworkID()), naming.VethGuestName(s.att.NetworkID())
	s.ns = s.att.NetworkID()
	subnet, err := naming.SubnetFor(s.ns)
	if err != nil {
		return err
	}
	s.subnet = subnet
	s.vgIP, s.routeTo = subnet.NetnsVethIP, naming.GuestRoutePrefix(subnet)

	// The attachment's TAP segment must be the one this sandbox's own id
	// derives. A mismatch means the caller is handing back an attachment from a
	// different sandbox (or from before the per-sandbox subnets existed), and
	// wiring it to the veth subnet this id derives would leave the host with a
	// route to a guest segment that nothing serves.
	if s.att.IP() != "" && s.att.IP() != subnet.GuestIP {
		return fmt.Errorf("%w: attachment guest address %q is not the one this network "+
			"id derives (%q); refusing to wire it", ports.ErrEgress, s.att.IP(), subnet.GuestIP)
	}
	s.att, err = s.att.WithGuestAddress(subnet.GuestIP, naming.PrefixLen)
	if err != nil {
		return fmt.Errorf("%w: record the guest address on the attachment: %w", ports.ErrEgress, err)
	}
	return nil
}

// createVeth creates the pair, moves one end into the namespace, addresses and
// brings up both ends, and adds the namespace's default route.
func (s *egressState) createVeth(ctx context.Context) error {
	if _, err := s.e.run(ctx, []string{"ip", "link", "add", s.vh, "type", "veth", "peer", "name", s.vg}); err != nil {
		if !isRouteExists(err) {
			return s.fail("create veth pair", err)
		}
		// File exists is the retry case only when the existing devices are
		// this sandbox's pair; verify before accepting or registering undo.
		if verr := s.verifyExistingVeth(ctx); verr != nil {
			return s.fail("verify existing veth pair", verr)
		}
	}
	// From here on the veth exists; every later failure must delete it.
	s.undo = append(s.undo, func() error {
		return s.undoRun(ctx, []string{"ip", "link", "del", s.vh})
	})

	if _, err := s.e.run(ctx, []string{"ip", "link", "set", s.vg, "netns", s.ns}); err != nil {
		if !isDeviceAbsent(err) || !s.vethPeerInNetns(ctx) {
			return s.fail("move veth into namespace", err)
		}
	}
	if _, err := s.e.run(ctx, []string{"ip", "addr", "add", s.subnet.HostVethIP + "/" + strconv.Itoa(vethPrefix), "dev", s.vh}); err != nil && !isRouteExists(err) {
		return s.fail("address the host veth end", err)
	}
	if _, err := s.e.run(ctx, []string{"ip", "link", "set", s.vh, "up"}); err != nil {
		return s.fail("bring the host veth end up", err)
	}
	// The in-namespace end must be ADDRESSED, not merely up. Up with no address
	// gives the namespace no route to its peer, so the guest's off-link packets
	// are dropped by the namespace itself (the fatal first defect).
	if _, err := s.e.run(ctx, []string{"ip", "netns", "exec", s.ns, "ip", "addr", "add", s.vgIP + "/" + strconv.Itoa(vethPrefix), "dev", s.vg}); err != nil && !isRouteExists(err) {
		return s.fail("address the namespace veth end", err)
	}
	if _, err := s.e.run(ctx, []string{"ip", "netns", "exec", s.ns, "ip", "link", "set", s.vg, "up"}); err != nil {
		return s.fail("bring the namespace veth end up", err)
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
	if _, err := s.e.run(ctx, []string{"ip", "netns", "exec", s.ns, "ip", "route", "add", "default", "via", s.subnet.HostVethIP}); err != nil && !isRouteExists(err) {
		return s.fail("add the namespace default route", err)
	}
	return nil
}

// addHostRoute adds the host's route back to the guest subnet, accepting a
// same-device existing route as idempotent and refusing a collision.
func (s *egressState) addHostRoute(ctx context.Context) error {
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
	if _, err := s.e.run(ctx, []string{"ip", "route", "add", s.routeTo, "dev", s.vh}); err != nil {
		if !isRouteExists(err) {
			return s.fail("add the host route to the guest subnet", err)
		}
		holder, herr := s.e.hostRouteDevice(ctx, s.routeTo)
		if herr != nil {
			return s.fail("read back the host route to the guest subnet", herr)
		}
		if holder != s.vh {
			// Nothing was created here yet, so nothing needs unwinding beyond
			// what the steps above made.
			uerr := s.unwind()
			var collisionErr error
			if holder == "" {
				collisionErr = fmt.Errorf("%w: subnet %s is already routed on the host by a "+
					"device the kernel will not name (%s returned no matching route), so this "+
					"sandbox (%s) cannot have it; re-id the sandbox",
					ports.ErrSubnetCollision, s.routeTo, "ip -4 route show "+s.routeTo, s.ns)
			} else {
				collisionErr = fmt.Errorf("%w: subnet %s is already routed via %s, so sandbox %s "+
					"(which derives the same /30) would share a host route with it and lose every "+
					"reply; re-id the sandbox", ports.ErrSubnetCollision, s.routeTo, holder, s.ns)
			}
			if uerr != nil {
				return errors.Join(collisionErr, uerr)
			}
			return collisionErr
		}
	}
	s.undo = append(s.undo, func() error {
		// The route names the device, so it must go before the delete below,
		// which the reverse-order unwind guarantees (this undo was appended
		// after the veth's).
		return s.undoRun(ctx, []string{"ip", "route", "del", s.routeTo, "dev", s.vh})
	})
	return nil
}

// enableForwarding turns on IPv4 forwarding inside the namespace and then on
// the host.
func (s *egressState) enableForwarding(ctx context.Context) error {
	// The NAMESPACE's forwarding. The sysctl is per namespace, so the host-wide
	// write below does not reach the packet before it crosses the veth: the
	// namespace is where it is first forwarded, from the TAP to the peer, and it
	// starts at 0. It goes after the route (there is no next hop to forward to
	// before it) and before the rule (a rule for packets the namespace has
	// already dropped is a rule that never counts).
	if err := s.e.enableNetnsForwarding(ctx, s.ns); err != nil {
		return s.fail("enable IPv4 forwarding inside the namespace", err)
	}

	// Forwarding is host-wide and not restored on teardown: another sandbox,
	// or the operator, may depend on it, and turning it off under a live
	// tenant would be the worse defect.
	if err := s.e.writeForwarding(); err != nil {
		return s.fail("enable IPv4 forwarding", err)
	}
	return nil
}

// configureProxyARP enables proxy ARP on the namespace's veth end.
func (s *egressState) configureProxyARP(ctx context.Context) error {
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
	if err := s.e.enableProxyARP(ctx, s.ns, s.vg); err != nil {
		return s.fail("enable proxy ARP inside the namespace", err)
	}
	return nil
}

// applyFirewall installs the FORWARD ACCEPT rules and then the MASQUERADE rule.
func (s *egressState) applyFirewall(ctx context.Context) error {
	// The FILTER half: the packet has to be permitted to be forwarded at all.
	// It goes after the veth and the host route, so the device the traffic
	// arrives on exists and the rules are part of wiring THIS sandbox rather
	// than a host-wide policy someone else owns; and before the masquerade
	// rule, because a NAT rule for a packet the filter table drops is a rule
	// that never matches — the exact state measured on the live host, where
	// FORWARD had policy DROP and had dropped 63 packets while the MASQUERADE
	// counter stayed at 0.
	// Registered BEFORE the insert: a failure halfway through AddForwardAccept
	// (the outbound rule inserted, the reply rule refused) must still reverse
	// the rule that was inserted, because the attachment is never persisted.
	s.undo = append(s.undo, func() error {
		return s.tool.DelForwardAccept(ctx, s.undoRunFunc(ctx), s.routeTo)
	})
	if err := s.tool.AddForwardAccept(ctx, s.e.run, s.routeTo); err != nil {
		return s.fail("accept forwarded sandbox traffic", err)
	}

	if err := s.tool.AddMasquerade(ctx, s.e.run, s.routeTo, s.up); err != nil {
		return s.fail("add the masquerade rule", err)
	}
	s.undo = append(s.undo, func() error {
		return s.tool.DelMasquerade(ctx, s.undoRunFunc(ctx), s.routeTo, s.up)
	})
	s.e.recordUplink(s.att.NetworkID(), s.up)
	// Registered after the record so an unwind after a later failure
	// (WithHostPeer/WithUplink) drops the in-memory uplink again; on success
	// the undo stack never runs and the record survives for teardown.
	s.undo = append(s.undo, func() error {
		s.e.forgetUplink(s.att.NetworkID())
		return nil
	})
	return nil
}

// undoRun runs one cleanup command on a context detached from the caller's
// cancellation and bounded by cleanupTimeout.
func (s *egressState) undoRun(ctx context.Context, argv []string) error {
	if len(argv) == 0 {
		return errors.New("empty undo argv")
	}
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	_, err := ports.Run(s.e.Runner, uctx, argv)
	return err
}

// undoRunFunc is the firewall tool's RunFunc form of undoRun, with one bounded
// context per call.
func (s *egressState) undoRunFunc(ctx context.Context) ports.RunFunc {
	return func(_ context.Context, argv []string) ([]byte, error) {
		if len(argv) == 0 {
			return nil, errors.New("empty undo argv")
		}
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		return ports.Run(s.e.Runner, uctx, argv)
	}
}

// unwind runs the recorded undos in reverse order and returns any errors.
func (s *egressState) unwind() error {
	var errs []error
	for i := len(s.undo) - 1; i >= 0; i-- {
		if err := s.undo[i](); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// fail unwinds what was committed and wraps the step error, reporting any
// unwind failure alongside it rather than swallowing it.
func (s *egressState) fail(step string, err error) error {
	base := fmt.Errorf("%w: %s: %w", ports.ErrEgress, step, err)
	if uerr := s.unwind(); uerr != nil {
		return errors.Join(base, fmt.Errorf("%w: unwind after %s: %w", ports.ErrEgress, step, uerr))
	}
	return base
}
