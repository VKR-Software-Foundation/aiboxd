package network

import (
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"fmt"
	"strings"
	"time"
)

// Carrier waits for LOWER_UP on the TAP named by att (run.sh:701-707), and
// returns ErrCarrierTimeout when it does not appear within the configured
// budget.
//
// THIS IS A POST-BOOT STEP, NOT PART OF Attach. A TAP has no carrier until a
// process holds its tun fd; that process is the VMM, and Attach runs before it
// (sandboxports.Network.Carrier states the same contract; domain/sandbox/usecase/provision.go calls this
// after Runtime.Boot returned). Calling this before Boot can only time out.
//
// It reads the ADMINISTRATIVE flag list between '<' and '>', exactly as the
// demo's own parser does (run.sh:503-508), because that is where both UP and
// LOWER_UP live. It never reads operstate: a TAP reports DOWN/NO-CARRIER until
// a process holds its tun fd, so an operstate assertion is a guaranteed false
// failure (run.sh:491-497). And it matches LOWER_UP as a whole flag, never as a
// substring of the flag list: "LOWER_UP" contains "UP", so a substring check
// for UP would both prove nothing and be unable to fail.
func (n *Network) Carrier(ctx context.Context, att model.Attachment) error {
	deadline := time.Now().Add(n.cfg.CarrierTimeout)
	var lastFlags string
	for {
		out, err := n.run(ctx, []string{"ip", "netns", "exec", att.NetworkID(), "ip", "-o", "link", "show", "dev", att.TAP()})
		if err != nil {
			return fmt.Errorf("%w: observing %s: %w", ErrCarrierTimeout, att.TAP(), err)
		}
		lastFlags = linkFlags(out)
		if HasFlag(lastFlags, "LOWER_UP") {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: waiting for %s: %w", ErrCarrierTimeout, att.TAP(), ctx.Err())
		case <-time.After(n.cfg.PollInterval):
		}
	}
	return fmt.Errorf("%w: %s reported flags %q after %s; LOWER_UP is set only while a process holds the tun fd, so the VMM did not attach to the NIC",
		ErrCarrierTimeout, att.TAP(), lastFlags, n.cfg.CarrierTimeout)
}

// linkFlags extracts the flag list `ip -o link show` prints between the first
// '<' and the following '>' (run.sh:503-504).
func linkFlags(out []byte) string {
	s := string(out)
	i := strings.IndexByte(s, '<')
	if i < 0 {
		return ""
	}
	rest := s[i+1:]
	if j := strings.IndexByte(rest, '>'); j >= 0 {
		return rest[:j]
	}
	return rest
}

// HasFlag reports whether the comma-separated flag list contains want as a
// whole flag, and never as a substring of another. This is what makes LOWER_UP
// and UP distinguishable: a bare strings.Contains(flags, "UP") would accept a
// link that only has LOWER_UP as well.
func HasFlag(flags, want string) bool {
	for _, f := range strings.Split(flags, ",") {
		if f == want {
			return true
		}
	}
	return false
}
