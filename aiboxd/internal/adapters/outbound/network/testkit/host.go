package testkit

import (
	"context"
	"errors"
)

// UplinkTo makes rec answer the default-route query, chaining onto whatever it
// already answers.
func UplinkTo(rec *Runner) {
	inner := rec.Respond
	rec.Respond = func(c Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, ErrNoOpinion) {
				return out, err
			}
		}
		if c.Name == "ip" && HasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(UplinkRoute + "\n"), nil
		}
		return nil, ErrNoOpinion
	}
}

// ProxyARPAnswers teaches rec to answer the proxy_arp read-back with value, so a
// test can pin the kernel's state without a kernel.
func ProxyARPAnswers(rec *Runner, value string) {
	inner := rec.Respond
	rec.Respond = func(c Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, ErrNoOpinion) {
				return out, err
			}
		}
		if IsProxyARPReadBack(c) {
			return []byte(value + "\n"), nil
		}
		return nil, ErrNoOpinion
	}
}

// IsProxyARPReadBack reports whether c is the `sysctl -n net.ipv4.conf.<iface>
// .proxy_arp` read-back Egress makes to verify its own write.
func IsProxyARPReadBack(c Cmd) bool {
	return c.Name == "ip" && HasPrefixArgs(c.Args, "netns", "exec") &&
		HasPrefixArgs(c.Args[3:], "sysctl", "-n")
}

// FilterTable makes rec answer `iptables -C FORWARD` from a table that records
// the FORWARD inserts it has already seen, which is what a real host does.
// Without it the runner's "no opinion => success" fallback would answer every
// check with "the rule is already there".
//
// It also models the OTHER host answer Egress depends on: the proxy_arp read-back
// returns the value the preceding write just set. Egress VERIFIES that write by
// reading it back, so a runner that answers every non-probe command with empty
// stdout models a namespace whose sysctl key does not resolve — which is the
// failure the verification exists to catch, not the state a successful Egress
// leaves behind.
func FilterTable(rec *Runner) {
	inner := rec.Respond
	var present []string
	// key is the direction+subnet pair, e.g. "-s 10.0.0.0/30", independent of
	// whether the argv is the -C or the -I form.
	key := func(args []string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-s" || args[i] == "-d" {
				return args[i] + " " + args[i+1]
			}
		}
		return ""
	}
	rec.Respond = func(c Cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, ErrNoOpinion) {
				return out, err
			}
		}
		if c.Name != "iptables" {
			return nil, ErrNoOpinion
		}
		switch {
		case HasPrefixArgs(c.Args, "-w", "-C", "FORWARD"):
			k := key(c.Args)
			for _, p := range present {
				if p == k {
					return nil, nil
				}
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		case HasPrefixArgs(c.Args, "-w", "-I", "FORWARD"):
			present = append(present, key(c.Args))
			return nil, nil
		case HasPrefixArgs(c.Args, "-w", "-D", "FORWARD"):
			k := key(c.Args)
			for i, p := range present {
				if p == k {
					present = append(present[:i], present[i+1:]...)
					return nil, nil
				}
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		}
		return nil, ErrNoOpinion
	}
	// The proxy_arp read-back, layered OUTSIDE the iptables switch above so it
	// answers regardless of which backend the test pinned.
	ProxyARPAnswers(rec, "1")
}

// Ctx is a plain background context, named short because these tests take no
// cancellation.
func Ctx() context.Context { return context.Background() }
