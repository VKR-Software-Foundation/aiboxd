package egress

import (
	"context"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// linkShowKind reports whether `ip -d -o link show` output names kind as the
// device's kind. The kind is a whitespace-delimited token; matching it as a
// token (not a substring) keeps a device whose NAME contains "veth" from
// passing as a veth device.
func linkShowKind(out []byte, kind string) bool {
	for _, f := range strings.Fields(string(out)) {
		if f == kind {
			return true
		}
	}
	return false
}

// isDeviceAbsent recognises the error `ip link set <dev> netns <ns>` returns
// when <dev> is no longer in the host because a previous Egress already moved
// it into the namespace.
func isDeviceAbsent(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "cannot find device") ||
		strings.Contains(msg, "does not exist") ||
		strings.Contains(msg, "no such device")
}

// verifyExistingVeth accepts a pre-existing pair only when it is this
// sandbox's own: <vh> must be a veth device and its peer <vg> must exist either
// in the host namespace or inside the sandbox namespace. Anything else is a
// name collision with a foreign device and is refused before anything is wired
// or any undo is registered, so the foreign device is never deleted.
func (s *egressState) verifyExistingVeth(ctx context.Context) error {
	out, err := s.e.run(ctx, []string{"ip", "-d", "-o", "link", "show", "dev", s.vh})
	if err != nil {
		return fmt.Errorf("%w: name collision: %s already exists but could not be read back (%v); "+
			"refusing to wire or delete a device this sandbox does not own",
			ports.ErrEgress, s.vh, err)
	}
	if !linkShowKind(out, "veth") {
		return fmt.Errorf("%w: name collision: %s already exists and is not a veth device; "+
			"the foreign device is left untouched", ports.ErrEgress, s.vh)
	}
	if _, err := s.e.run(ctx, []string{"ip", "-o", "link", "show", "dev", s.vg}); err == nil {
		return nil
	}
	if _, err := s.e.run(ctx, []string{"ip", "netns", "exec", s.ns, "ip", "-o", "link", "show", "dev", s.vg}); err == nil {
		return nil
	}
	return fmt.Errorf("%w: name collision: %s exists as a veth but its peer %s is in neither the "+
		"host nor namespace %s; the foreign device is left untouched",
		ports.ErrEgress, s.vh, s.vg, s.ns)
}

// vethPeerInNetns reports whether <vg> is already inside the sandbox
// namespace, which is the state a retried Egress meets after a prior attempt
// moved it there.
func (s *egressState) vethPeerInNetns(ctx context.Context) bool {
	_, err := s.e.run(ctx, []string{"ip", "netns", "exec", s.ns, "ip", "-o", "link", "show", "dev", s.vg})
	return err == nil
}
