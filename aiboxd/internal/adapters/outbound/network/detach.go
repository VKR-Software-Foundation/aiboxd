package network

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/domain/sandbox/model"
)

// cleanupTimeout bounds a teardown that runs on a context detached from its
// caller: every step is a single ip(8) invocation, so this is far past the time
// any of them needs, and small enough that a wedged command fails the cleanup
// rather than hanging a daemon shutdown.
const cleanupTimeout = 30 * time.Second

// detached returns ctx without the caller's cancellation, bounded by
// cleanupTimeout. Cleanup paths use it so they still run when the request that
// caused them was cancelled (see Detach and cleanup).
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// fallbackNetnsName derives the namespace name from a TAP when the attachment
// carries no NetworkID. A TAP that FitName truncated to TapNameMaxLen is
// `tap-<one char>_<9-char hash of the full id>`, and NetnsName of that same
// long id is `netns-<same hash>`. Hashing the truncated TAP again would produce
// a different name and Detach would delete a namespace that does not exist.
func fallbackNetnsName(tap string) string {
	if strings.HasPrefix(tap, "tap-") && len(tap) == naming.TapNameMaxLen {
		trimmed := tap[len("tap-"):]
		if trimmed[1] == '_' {
			return "netns-" + trimmed[2:]
		}
	}
	return naming.NetnsName(strings.TrimPrefix(tap, "tap-"))
}

// Detach implements sandboxports.Network.
//
// The order is the demo's cleanup, and it must not be inverted: deleting the
// namespace destroys the TAP inside it (run.sh's cleanup), so the TAP deletion is
// a best-effort sweep for a device that leaked into the root namespace, not a
// required step.
//
//	run.sh cleanup()  ip netns del "$NETNS"
//	run.sh cleanup()  ip link del "$TAP"
//
// It is safe to call twice and for a namespace that never existed or is already
// gone: those failures are recognised and ignored, while anything else is
// reported so a genuinely stuck namespace does not look detached.
func (n *Network) Detach(ctx context.Context, att model.Attachment) error {
	if att.IsZero() {
		// Nothing was ever created, so nothing can be removed. This is the
		// zero Attachment a failed Attach returns.
		return nil
	}
	// Detach is compensation, and it is often called from a request whose context
	// the caller has already cancelled (a stop issued after the client gave up).
	// The production runner is exec.CommandContext, which refuses to start once
	// ctx is done, so forwarding the caller's context here would make a cancelled
	// stop leave the namespace, the TAP and the veth behind. Run the teardown on a
	// detached context bounded by a fixed budget instead.
	ctx, cancel := detached(ctx)
	defer cancel()
	var errs []error
	name := att.NetworkID()
	if name == "" {
		name = fallbackNetnsName(att.TAP())
	}
	// The NAT rule goes first: it lives in the ROOT namespace and would
	// survive `ip netns del`, so removing it afterwards would leave it behind.
	n.egress.DetachRule(ctx, att, &errs)
	if _, err := n.run(ctx, []string{"ip", "netns", "del", name}); err != nil && !isAlreadyGone(err) { // run.sh cleanup()
		errs = append(errs, fmt.Errorf("network: delete namespace %s: %w", name, err))
	}
	// The veth goes AFTER the namespace: deleting the namespace takes the
	// in-namespace end with it, so the host end is the one that still has work
	// to do, and deleting it first would leave the peer dangling.
	//
	// The HOST ROUTE to the guest subnet goes before the device it names: a
	// route to a deleted device is not reliably cleaned up by every kernel, and
	// a stale route is a silent blackhole for whichever sandbox next derives
	// that /30.
	if att.HostPeer() != "" {
		n.egress.DeleteHostRoute(ctx, att, att.HostPeer(), &errs)
		n.egress.DeleteHostVeth(ctx, att.HostPeer(), &errs)
	}
	if att.TAP() != "" {
		if _, err := n.run(ctx, []string{"ip", "link", "del", att.TAP()}); err != nil && !isAlreadyGone(err) { // run.sh cleanup()
			errs = append(errs, fmt.Errorf("network: delete TAP %s: %w", att.TAP(), err))
		}
	}
	return errors.Join(errs...)
}
