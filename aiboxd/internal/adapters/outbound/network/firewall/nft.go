package firewall

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// nft writes the same rule in the nft frontend's own table.
type nft struct{}

func (nft) Name() string { return "nft" }

// Uplink returns the device `ip -4 route show default` names.
func (nft) Uplink(ctx context.Context, run ports.RunFunc) (string, error) {
	out, err := run(ctx, []string{"ip", "-4", "route", "show", "default"})
	if err != nil {
		return "", fmt.Errorf("read the default route: %w", err)
	}
	return defaultDev(string(out))
}

// masqueradeRuleBody is the nft rule body for the SNAT rule, spelled once so
// the list, the add and the delete cannot name different matches.
func masqueradeRuleBody(subnet, uplink string) []string {
	return []string{"ip", "saddr", subnet, "oifname", uplink, "masquerade"}
}

// listPostrouting returns the `ip aiboxd postrouting` chain with its handles,
// which is what chainHasRule inspects. A chain that does not exist yet exits
// non-zero; the caller reads that as "no rules", not as a failure, because that
// is the first-run state.
func listPostrouting(ctx context.Context, run ports.RunFunc) ([]byte, error) {
	return listChain(ctx, run, "postrouting")
}

func listChain(ctx context.Context, run ports.RunFunc, chain string) ([]byte, error) {
	return run(ctx, []string{"nft", "-a", "list", "chain", "ip", "aiboxd", chain})
}

// AddMasquerade installs the SNAT rule for subnet on uplink, once.
//
// nft has no deduplication at all — a rule added twice IS two rules — so the
// same `-a list chain` + chainHasRule check AddForwardAccept already uses is the
// only thing that makes a repeated Egress idempotent here.
func (nft) AddMasquerade(ctx context.Context, run ports.RunFunc, subnet, uplink string) error {
	_, err := run(ctx, []string{"nft", "add", "table", "ip", "aiboxd"})
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	if _, err := run(ctx, []string{"nft", "add", "chain", "ip", "aiboxd", "postrouting",
		"{", "type", "nat", "hook", "postrouting", "priority", "100", ";", "}"}); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	body := masqueradeRuleBody(subnet, uplink)
	out, lerr := listPostrouting(ctx, run)
	if lerr == nil {
		if chainHasRule(out, body) {
			return nil
		}
	} else if !IsRuleGone(lerr) {
		return lerr
	}
	_, err = run(ctx, append([]string{"nft", "add", "rule", "ip", "aiboxd", "postrouting"}, body...))
	return err
}

// DelMasquerade removes every copy of the rule for subnet on uplink.
//
// `nft delete rule <body>` removes one copy, so the delete repeats until the
// chain listing no longer contains the body, bounded like the iptables path.
// A chain that does not exist is the converged end state, not an error.
func (nft) DelMasquerade(ctx context.Context, run ports.RunFunc, subnet, uplink string) error {
	return deleteNftRuleUntilAbsent(ctx, run, "postrouting", masqueradeRuleBody(subnet, uplink))
}

// deleteNftRuleUntilAbsent removes every copy of one nft rule body from chain.
// A missing chain is the converged end state; any other list or exec error is
// propagated rather than mistaken for absence.
func deleteNftRuleUntilAbsent(ctx context.Context, run ports.RunFunc, chain string, body []string) error {
	remove := append([]string{"nft", "delete", "rule", "ip", "aiboxd", chain}, body...)
	for i := 0; i < masqueradeDeleteCap; i++ {
		out, err := listChain(ctx, run, chain)
		if err != nil {
			if IsRuleGone(err) {
				return nil
			}
			return err
		}
		if !chainHasRule(out, body) {
			return nil
		}
		if _, err := run(ctx, remove); err != nil {
			if IsRuleGone(err) {
				return nil
			}
			return err
		}
	}
	return fmt.Errorf("the nft rule is still present after %d deletes: %w", masqueradeDeleteCap, ports.ErrEgress)
}

// AddForwardAccept mirrors AddMasquerade exactly, because the two are the same
// NAT/filter pair and splitting them across differently shaped structures would
// leave the rule in a chain whose hook was never declared:
//
//	table  — the same `ip aiboxd` table, created once and shared
//	chain  — a typed hook chain, `type filter hook forward`, the filter
//	         counterpart of the masquerade chain's postrouting hook
//	rule   — the same match, `ip saddr` for the outbound packet and `ip daddr`
//	         for the reply
//
// The forward chain carries an explicit negative priority so it is evaluated
// BEFORE competing filter base chains at the standard priority 0 (a host
// firewall or container engine's DROP chain among them). Equal-priority base
// chains have no guaranteed relative order, so omitting the priority could let
// a DROP chain run first and drop the sandbox's traffic before this ACCEPT.
//
// Idempotency uses nft's own semantics: a rule added twice is two rules, so the
// chain is listed first and a rule already present is skipped. `nft list chain`
// exits non-zero for a chain that does not exist yet, which is the first-run
// case and means "not present", not a failure.
func (nft) AddForwardAccept(ctx context.Context, run ports.RunFunc, subnet string) error {
	if _, err := run(ctx, []string{"nft", "add", "table", "ip", "aiboxd"}); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	if _, err := run(ctx, []string{"nft", "add", "chain", "ip", "aiboxd", "forward",
		"{", "type", "filter", "hook", "forward", "priority", "-10", ";", "}"}); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	for _, dir := range []string{"saddr", "daddr"} {
		body := []string{"ip", dir, subnet, "accept"}
		out, lerr := listChain(ctx, run, "forward")
		if lerr == nil {
			if chainHasRule(out, body) {
				continue
			}
		} else if !IsRuleGone(lerr) {
			return lerr
		}
		if _, err := run(ctx, append([]string{"nft", "add", "rule", "ip", "aiboxd", "forward"}, body...)); err != nil {
			return err
		}
	}
	return nil
}

// DelForwardAccept removes every copy of both rules, converging like the
// masquerade teardown and tolerating an already-missing chain.
func (nft) DelForwardAccept(ctx context.Context, run ports.RunFunc, subnet string) error {
	var errs []error
	for _, dir := range []string{"saddr", "daddr"} {
		body := []string{"ip", dir, subnet, "accept"}
		if err := deleteNftRuleUntilAbsent(ctx, run, "forward", body); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// chainHasRule reports whether nft's chain listing already contains a rule with
// exactly want as its BODY (the part after `nft add rule <table> <chain>`).
//
// The listing prints a handle comment before the body of each rule, and
// `ip saddr 10.0.0.0/30 accept` is a whole run of tokens, so a space-delimited
// containment test on the normalised line is exact enough to tell "already
// there" from "not there" without parsing nft's comment syntax.
func chainHasRule(out []byte, want []string) bool {
	if len(want) == 0 {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.ReplaceAll(line, "\"", "")
		line = strings.ReplaceAll(line, "'", "")
		fields := strings.Fields(line)
		for start := 0; start+len(want) <= len(fields); start++ {
			match := true
			for j := range want {
				if fields[start+j] != want[j] {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
	}
	return false
}
