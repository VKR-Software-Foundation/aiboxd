// Package firewall holds the two FirewallTool implementations: iptables and
// nft. They are the only place the two frontends differ; the sequence that
// drives them lives in the egress slice.
package firewall

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// masqueradeDeleteCap bounds DelMasquerade's convergence loop.
//
// A single `-D` removes one copy, so a host carrying N copies needs N deletes.
// N should be 1 now that AddMasquerade checks first, but a host that predates
// the check can carry a handful, and a loop with no bound can hang a sandbox
// stop on a firewall frontend that never confirms the delete. Eight is past any
// plausible real-world duplicate count and small enough that a stuck frontend
// fails the stop instead of hanging it.
const masqueradeDeleteCap = 8

// IPTables returns the legacy/nft-compatible iptables frontend, as a
// ports.FirewallTool.
//
// -w waits for the xtables lock rather than failing when another sandbox is
// mid-rule.
func IPTables() ports.FirewallTool { return iptables{} }

// NFT returns the nft frontend.
func NFT() ports.FirewallTool { return nft{} }

// instantiations pins the interface each frontend satisfies, so the two cannot
// drift from port without this package failing to build.
var (
	_ ports.FirewallTool = iptables{}
	_ ports.FirewallTool = nft{}
)

// iptables writes the rule with the legacy/nft-compatible frontend.
type iptables struct{}

func (iptables) Name() string { return "iptables" }

// Uplink returns the device `ip -4 route show default` names.
func (iptables) Uplink(ctx context.Context, run ports.RunFunc) (string, error) {
	out, err := run(ctx, []string{"ip", "-4", "route", "show", "default"})
	if err != nil {
		return "", fmt.Errorf("read the default route: %w", err)
	}
	return defaultDev(string(out))
}

// masqueradeSpec is the rule body, minus its verb, spelled once so the check,
// the append and the delete cannot name different matches.
func masqueradeSpec(subnet, uplink string) []string {
	return []string{"-s", subnet, "-o", uplink, "-j", "MASQUERADE"}
}

// AddMasquerade installs the SNAT rule for subnet on uplink.
//
// It checks with `-C` first, exactly as AddForwardAccept does: the desired end
// state is ONE rule per subnet, and a bare `-A` stacked a second identical rule
// on every repeated Egress. A live host showed the result —
//
//	ip saddr 10.0.0.0/30 oifname "wlp5s0" masquerade   (37 pkts)
//	ip saddr 10.0.0.0/30 oifname "wlp5s0" masquerade   (0 pkts)
//
// — where the second rule can never match and a teardown that deleted one copy
// left the other behind.
//
// An error from `-C` is read as "not present", not as a failure, for the same
// reason as AddForwardAccept: iptables exits 1 for both a missing rule and an
// unusable table, and refusing to insert on the second would fail the sandbox
// on a host where the rule is simply absent. The `-A` that follows reports the
// real problem.
func (iptables) AddMasquerade(ctx context.Context, run ports.RunFunc, subnet, uplink string) error {
	spec := masqueradeSpec(subnet, uplink)
	check := append([]string{"iptables", "-w", "-t", "nat", "-C", "POSTROUTING"}, spec...)
	if _, err := run(ctx, check); err == nil {
		return nil
	}
	add := append([]string{"iptables", "-w", "-t", "nat", "-A", "POSTROUTING"}, spec...)
	_, err := run(ctx, add)
	return err
}

// DelMasquerade removes every copy of the rule for subnet on uplink.
//
// It deletes until `-C` reports the rule gone, not once: teardown has to
// CONVERGE, or a host that already carries duplicates keeps all but one of them
// for the life of the host. The loop is bounded by masqueradeDeleteCap so a
// frontend that never confirms the delete fails the stop rather than hanging it.
//
// A delete that fails because the rule is already gone ends the loop cleanly:
// that is the end state being asked for.
func (iptables) DelMasquerade(ctx context.Context, run ports.RunFunc, subnet, uplink string) error {
	spec := masqueradeSpec(subnet, uplink)
	check := append([]string{"iptables", "-w", "-t", "nat", "-C", "POSTROUTING"}, spec...)
	del := append([]string{"iptables", "-w", "-t", "nat", "-D", "POSTROUTING"}, spec...)
	return deleteUntilAbsent(ctx, run, check, del)
}

// deleteUntilAbsent is the shared convergence loop used by both backends.
//
// present is one argv whose success means "at least one copy is still there";
// remove is one argv that removes one copy. It stops when the check fails, when
// the remove reports the rule is gone, or at masqueradeDeleteCap, and the cap
// being reached is an error: the caller must be able to tell a converged delete
// from a stuck one.
func deleteUntilAbsent(ctx context.Context, run ports.RunFunc, present, remove []string) error {
	var errs []error
	for i := 0; i < masqueradeDeleteCap; i++ {
		if _, err := run(ctx, present); err != nil {
			if IsRuleGone(err) {
				return nil
			}
			errs = append(errs, err)
			return errors.Join(errs...)
		}
		if _, err := run(ctx, remove); err != nil {
			if IsRuleGone(err) {
				return nil
			}
			errs = append(errs, err)
			return errors.Join(errs...)
		}
	}
	return fmt.Errorf("the rule is still present after %d deletes: %w", masqueradeDeleteCap, ports.ErrEgress)
}

// forwardAcceptSpecs returns the two FORWARD matches as [direction, subnet]
// pairs: the outbound packet is matched by its SOURCE, the reply by its
// DESTINATION. They are the same match for insert, check and delete, so every
// one of those three commands is built from this one source and cannot name a
// different subnet or direction than the others.
func forwardAcceptSpecs(subnet string) [][2]string {
	return [][2]string{{"-s", subnet}, {"-d", subnet}}
}

// AddForwardAccept permits subnet through the host's FORWARD chain in both
// directions.
//
// -I FORWARD 1, never -A. A host running a container engine has Docker's
// DOCKER-USER and DOCKER-FORWARD jumps at the top of FORWARD and a chain policy
// of DROP behind them; -A appends AFTER those jumps, so the ACCEPT is never
// evaluated and the rule is inert while `iptables -L` shows it looking correct.
// Position 1 is inserted ahead of them, which is the only place the ACCEPT is
// consulted before the DROP.
//
// Each rule is checked with -C first and skipped when already present, in the
// same spirit as isRouteExists for the host route: the desired end state is
// exactly one rule per direction, so a duplicated Egress does not stack a second
// copy that only one Detach will then remove.
//
// An error from -C is read as "not present", not as a failure: iptables exits 1
// for both a missing rule and an unusable table, and refusing to insert on the
// second would fail the sandbox on a host where the rule is simply absent. The
// -I that follows reports the real problem.
func (iptables) AddForwardAccept(ctx context.Context, run ports.RunFunc, subnet string) error {
	for _, spec := range forwardAcceptSpecs(subnet) {
		if _, err := run(ctx, []string{"iptables", "-w", "-C", "FORWARD", spec[0], spec[1], "-j", "ACCEPT"}); err == nil {
			continue
		}
		if _, err := run(ctx, []string{"iptables", "-w", "-I", "FORWARD", "1", spec[0], spec[1], "-j", "ACCEPT"}); err != nil {
			return err
		}
	}
	return nil
}

// DelForwardAccept removes every copy of both rules, with the same match they
// were added with: -D matches on the specification, so a different subnet or
// the wrong direction would find nothing and leak the other rule.
//
// Like the masquerade teardown it probes with -C and deletes until the rule is
// absent, bounded by masqueradeDeleteCap, so a host that carries duplicates
// converges and a frontend that never confirms the delete fails instead of
// hanging. A rule that is already gone is not an error, and neither is the
// second direction: the two deletes are independent, so one failing must not
// skip the other.
func (iptables) DelForwardAccept(ctx context.Context, run ports.RunFunc, subnet string) error {
	var errs []error
	for _, spec := range forwardAcceptSpecs(subnet) {
		check := []string{"iptables", "-w", "-C", "FORWARD", spec[0], spec[1], "-j", "ACCEPT"}
		del := []string{"iptables", "-w", "-D", "FORWARD", spec[0], spec[1], "-j", "ACCEPT"}
		if err := deleteForwardUntilAbsent(ctx, run, check, del); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// deleteForwardUntilAbsent is the FORWARD delete loop. It deletes first and
// then probes: a missing rule is reported by `-D` itself as "Bad rule", and
// probing first would emit no delete on a host whose FORWARD table the caller
// knows carries the rule (including recorders that do not model the table).
// The loop stops when the delete or the probe reports the rule gone, when the
// probe reports a real error, or at masqueradeDeleteCap.
//
// "Gone" from the DELETE is not enough. `-D` reports "Bad rule" for a rule that
// is not in the chain and has no handle to re-check, so the report is CONFIRMED
// by re-running the probe (confirmIptablesAbsent): a probe that still finds the
// rule means another copy survived and the loop deletes again; a probe that
// finds it gone is the end state; a probe that fails with a real error is
// reported. The probe after a SUCCESSFUL delete is already that confirmation and
// is unchanged.
func deleteForwardUntilAbsent(ctx context.Context, run ports.RunFunc, check, remove []string) error {
	for i := 0; i < masqueradeDeleteCap; i++ {
		if _, err := run(ctx, remove); err != nil {
			if !IsRuleGone(err) {
				return err
			}
			state, cerr := confirmIptablesAbsent(ctx, run, check)
			if cerr != nil {
				return cerr
			}
			if state == absentConfirmed {
				return nil
			}
			// Another copy survived: delete once more within the bound.
			continue
		}
		if _, err := run(ctx, check); err != nil {
			if IsRuleGone(err) {
				return nil
			}
			return err
		}
	}
	return fmt.Errorf("the FORWARD rule is still present after %d deletes: %w", masqueradeDeleteCap, ports.ErrEgress)
}

// defaultDev extracts the device from `ip -4 route show default` output,
// e.g. "default via 192.168.1.1 dev wlp2s0 proto dhcp metric 600".
//
// An empty result is an error rather than a guess: masquerading on the wrong
// interface silently drops every reply.
func defaultDev(out string) (string, error) {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		for i, w := range f {
			if w == "dev" && i+1 < len(f) {
				return f[i+1], nil
			}
		}
	}
	return "", errors.New("no default route: the host has no uplink to masquerade on")
}

// IsRuleGone recognises a delete of a rule that is not there, which is the
// expected outcome of a second Detach.
//
// It is exported because the egress teardown and the root Detach both have to
// tell "already gone" from a real failure, and neither may import the other's
// internals to do it.
func IsRuleGone(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "bad rule") ||
		strings.Contains(msg, "no chain/target/match") ||
		strings.Contains(msg, "does not exist") ||
		(strings.Contains(msg, "could not process rule") && strings.Contains(msg, "no such file or directory"))
}
