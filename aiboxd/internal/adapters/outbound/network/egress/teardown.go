package egress

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/domain/sandbox/model"
)

// DetachRule removes the NAT rule and the FORWARD ACCEPTs for att's subnet. It
// runs BEFORE the namespace is deleted because the rules live in the root
// namespace and would otherwise outlive it. The veth is removed separately,
// AFTER the namespace — see the root Detach.
//
// All three are removed before the host route too, and that is where they
// belong: the route delete is the step that needs the attachment's HostPeer, and
// the rules do not. A FORWARD ACCEPT left behind would keep this sandbox's /30
// forwardable for a sandbox that no longer exists — a small widening, but one
// with no owner left to justify it.
func (e *Egress) DetachRule(ctx context.Context, att model.Attachment, errs *[]error) {
	networkID := att.NetworkID()
	up := att.Uplink()
	known := up != ""
	if !known {
		up, known = e.recordedUplink(networkID)
	}
	if att.HostPeer() == "" && !known {
		// Egress never ran for this attachment in this process (a create that
		// failed before it, or one recorded before egress existed). Running
		// `iptables -D` now would report a rule that was never installed and
		// turn a clean stop into a Failed sandbox.
		return
	}
	tool, err := e.firewallTool()
	if err != nil {
		// The tool went away between Egress and Detach. A leaked rule is
		// reported rather than hidden.
		*errs = append(*errs, err)
		return
	}
	if !known {
		// No uplink recorded on the attachment or in this process (for example
		// an attachment persisted before uplink was stored): fall back to the
		// host's current default route.
		var uerr error
		up, uerr = tool.Uplink(ctx, e.run)
		if uerr != nil {
			*errs = append(*errs, fmt.Errorf("read the default uplink: %w", uerr))
			return
		}
	}
	// The SAME derivation Egress used, from the same id, so the delete names
	// exactly the subnet the insert named.
	subnet, serr := naming.SubnetFor(networkID)
	if serr != nil {
		*errs = append(*errs, serr)
		return
	}
	routeTo := naming.GuestRoutePrefix(subnet)
	// The tool decides absence; the caller must not re-decide from a message.
	// Both deletes below converge internally and confirm a gone classification
	// against the host, so an error arriving here is a real failure: supposing
	// its wording means "already gone" would report a stop as clean on the
	// strength of a string, which is the defect this check used to be.
	if derr := tool.DelMasquerade(ctx, e.run, routeTo, up); derr != nil {
		*errs = append(*errs, fmt.Errorf("remove the masquerade rule: %w", derr))
	}
	if derr := tool.DelForwardAccept(ctx, e.run, routeTo); derr != nil {
		*errs = append(*errs, fmt.Errorf("remove the FORWARD ACCEPT rules: %w", derr))
	}
	e.forgetUplink(networkID)
}

// DeleteHostRoute removes the host's route back to the guest subnet. It runs
// BEFORE the veth is deleted: a route naming a device that is about to go is
// not reliably cleaned up by every kernel, and a stale route is a silent
// blackhole for whichever sandbox next derives that /30.
func (e *Egress) DeleteHostRoute(ctx context.Context, att model.Attachment, veth string, errs *[]error) {
	// No recorded peer means Egress never ran, so there is no route of this
	// sandbox's to remove. Running `ip route del` anyway would delete an
	// unrelated sandbox's route if `dev ""` happened to resolve, or report an
	// error for a route that was never added — either of which turns a clean
	// stop into a Failed sandbox.
	if veth == "" {
		return
	}
	subnet, err := naming.SubnetFor(att.NetworkID())
	if err != nil {
		*errs = append(*errs, err)
		return
	}
	routeTo := naming.GuestRoutePrefix(subnet)
	if _, err := e.run(ctx, []string{"ip", "route", "del", routeTo, "dev", veth}); err != nil && !IsAlreadyGone(err) && !IsRouteGone(err) {
		*errs = append(*errs, fmt.Errorf("delete host route %s dev %s: %w", routeTo, veth, err))
	}
}

// DeleteHostVeth removes the host end of the pair.
func (e *Egress) DeleteHostVeth(ctx context.Context, veth string, errs *[]error) {
	if _, err := e.run(ctx, []string{"ip", "link", "del", veth}); err != nil && !IsAlreadyGone(err) {
		*errs = append(*errs, fmt.Errorf("delete host veth %s: %w", veth, err))
	}
}

// isRouteExists recognises `ip route add` refusing a route that is already
// there, which is the desired end state for a repeated Egress.
func isRouteExists(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "file exists") || strings.Contains(msg, "exclusive")
}

// IsRouteGone recognises a delete of a route that is not there, which is the
// expected outcome of a second Detach.
func IsRouteGone(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such process") ||
		strings.Contains(msg, "cannot find device") ||
		strings.Contains(msg, "no such device")
}

// IsAlreadyGone recognises the errors the kernel returns for a namespace or
// device that is not there, which are the expected outcome of a second Detach.
//
// It is exported because the root Detach deletes the namespace and TAP itself
// and must make the same judgement, without importing this package's internals.
func IsAlreadyGone(err error) bool {
	var ce *ports.CmdError
	if errors.As(err, &ce) {
		msg := strings.ToLower(ce.Stderr)
		if strings.Contains(msg, "no such file or directory") ||
			strings.Contains(msg, "cannot remove namespace file") ||
			strings.Contains(msg, "cannot find device") ||
			strings.Contains(msg, "no such device") {
			return true
		}
	}
	// A runner that reports only a message (a recorder, a shim) is recognised
	// by the same phrases.
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "cannot find device") ||
		strings.Contains(msg, "no such device")
}
