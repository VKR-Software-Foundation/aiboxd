package network

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/domain/sandbox/model"
)

// Attach implements sandboxports.Network.
//
// The order is the demo's, and it is not free to change: the TAP lives inside
// the namespace, so the namespace must exist first; the address needs the
// device; the link can only be brought up after it exists; and carrier can only
// be observed after the link is up.
//
//	run.sh  ip netns add "$NETNS"
//	run.sh  ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID"
//	run.sh  ip netns exec "$NETNS" ip addr add "$HOST_IP/30" dev "$TAP"
//	run.sh  ip netns exec "$NETNS" ip link set "$TAP" up
//	run.sh  ip netns exec "$NETNS" ip link set lo up
//
// It returns as soon as the link is administratively up. It does NOT wait for
// carrier: LOWER_UP requires a holder of the tun fd, that holder is the VMM, and
// the VMM has not been started yet when Attach runs (see the package comment).
// A failure at any step removes what it created, so a half-built attachment is
// never handed back.
func (n *Network) Attach(ctx context.Context, sandboxID string) (model.Attachment, error) {
	if sandboxID == "" {
		return model.Attachment{}, fmt.Errorf("%w: empty sandbox id", ErrInvalidConfig)
	}

	name := naming.NetnsName(sandboxID)
	tap := naming.TapName(sandboxID)
	// The addresses are THIS sandbox's, not a shared constant: see
	// naming.SubnetFor. The TAP's address is the guest's gateway, so it travels
	// with the attachment's prefix and the kata payload derives the gateway from
	// it.
	subnet, err := naming.SubnetFor(name)
	if err != nil {
		return model.Attachment{}, err
	}
	att, err := model.NewAttachment(model.AttachmentSpec{
		NetworkID: name,
		TAP:       tap,
		IP:        subnet.GuestIP,
		PrefixLen: prefixLen,
		// The guest MAC: it reaches fc.json as guest_mac (the demo's fc.json guest_mac) and the
		// kata UpdateInterface payload as HwAddr. It is not a host address.
		MAC: naming.MACForSandbox(sandboxID),
	})
	if err != nil {
		return model.Attachment{}, err
	}

	steps := []struct {
		wrap error
		cmd  []string
	}{
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "tuntap", "add", tap, "mode", "tap", "user", strconv.FormatUint(uint64(n.cfg.VMMUID), 10)}}, // run.sh: ip tuntap add
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "addr", "add", subnet.HostIP + "/" + strconv.Itoa(prefixLen), "dev", tap}},                  // run.sh: ip addr add
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "link", "set", tap, "up"}},                                                                  // run.sh: ip link set <tap> up
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "link", "set", "lo", "up"}},                                                                 // run.sh: ip link set lo up
	}

	// THE NAMESPACE CREATION IS DELIBERATELY NOT IN `steps`, and the boolean it
	// sets is what the failure path below must consult. `ip netns add` fails
	// EEXIST when a handle of this name already exists — which, because the id
	// and therefore the name restart at sb-1 on every daemon process while
	// <NetNSDir> survives a restart, is the MOMENT a previous daemon's namespace
	// is still there. That namespace is BY DEFINITION not this call's, and it may
	// be LIVE (a surviving VMM of the previous daemon); deleting it is the
	// live-namespace steal naming.FitName's doc comment records as previously
	// fixed (naming/naming.go FitName). So cleanup deletes the namespace only
	// when this Attach created it.
	createdNS := false
	if _, err := n.run(ctx, []string{"ip", "netns", "add", name}); err != nil { // run.sh: ip netns add
		n.cleanup(ctx, name, tap, false)
		return model.Attachment{}, fmt.Errorf("%w: %w%s", ErrNetNSCreate, err, alreadyExistsNote(err))
	}
	createdNS = true

	for _, s := range steps {
		if _, err := n.run(ctx, s.cmd); err != nil {
			// The namespace exists by now — this call created it — and an
			// attachment nobody was told about is one nobody will Detach.
			n.cleanup(ctx, name, tap, createdNS)
			if s.wrap != nil {
				return model.Attachment{}, fmt.Errorf("%w: %w", s.wrap, err)
			}
			return model.Attachment{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
		}
	}

	return att, nil
}

// alreadyExistsNote names the EEXIST case plainly, or returns "" for anything
// else.
//
// It is a NOTE appended to the ErrNetNSCreate wrap rather than a replacement for
// it: an EEXIST means "a namespace with this name already exists", and since the
// name is derived from the sandbox id alone, the holder is either a previous
// daemon's surviving namespace or a startup reconcile that did not run. Saying so
// is the difference between an operator who looks at `ip netns list` and one who
// reinstalls the host.
func alreadyExistsNote(err error) string {
	if !isNamespaceExists(err) {
		return ""
	}
	return ": a namespace with this name already exists and is not managed by this create"
}

// isNamespaceExists recognises the kernel/iproute2 EEXIST answer to `ip netns
// add`, which is the ONE netns error that means "the name is taken".
//
// It is the opposite question to isAlreadyGone, and they are deliberately
// separate functions: isAlreadyGone asks "was this already absent" and is used on
// DELETION (where absence is success), while this asks "is something already
// there" and is used on CREATION (where existence is a refusal that must not be
// cleaned up). Folding "File exists" into isAlreadyGone would make Detach treat a
// LIVE namespace as successfully removed and report success while doing nothing.
func isNamespaceExists(err error) bool {
	var ce *ports.CmdError
	if errors.As(err, &ce) {
		return strings.Contains(strings.ToLower(ce.Stderr), "file exists")
	}
	// A runner that reports only a message (a recorder, a shim) is recognised by
	// the same phrase.
	return strings.Contains(strings.ToLower(err.Error()), "file exists")
}
