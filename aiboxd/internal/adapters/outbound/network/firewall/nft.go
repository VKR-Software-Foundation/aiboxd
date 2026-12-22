package firewall

import (
	"context"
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

// DelMasquerade removes every copy of the rule for subnet on uplink. A chain that
// does not exist is the converged end state, not an error.
func (nft) DelMasquerade(ctx context.Context, run ports.RunFunc, subnet, uplink string) error {
	return deleteNftRuleUntilAbsent(ctx, run, "postrouting", [][]string{masqueradeRuleBody(subnet, uplink)})
}

// deleteNftRuleUntilAbsent removes every copy of every wanted rule body from
// chain, one handle per iteration, bounded by masqueradeDeleteCap.
//
// nft 1.x has no body-match delete, so the handle is a rule's only identifier:
// one handle removes one rule, a repeated identical body carries its own handle
// each time, and the loop re-lists until no wanted body is left. A missing chain
// is the converged end state; any other list or exec error is propagated rather
// than mistaken for absence. A delete reporting the rule gone is confirmed by
// confirmNftAbsent.
func deleteNftRuleUntilAbsent(ctx context.Context, run ports.RunFunc, chain string, want [][]string) error {
	for i := 0; i < masqueradeDeleteCap; i++ {
		out, err := listChain(ctx, run, chain)
		if err != nil {
			if IsRuleGone(err) {
				return nil
			}
			return err
		}
		handle, found, herr := nftRuleHandle(out, chain, want)
		if herr != nil {
			return herr
		}
		if !found {
			return nil
		}
		remove := []string{"nft", "delete", "rule", "ip", "aiboxd", chain, "handle", handle}
		if _, err := run(ctx, remove); err != nil {
			if !IsRuleGone(err) {
				return err
			}
			state, cerr := confirmNftAbsent(ctx, run, chain, want)
			if cerr != nil {
				return cerr
			}
			if state == absentConfirmed {
				return nil
			}
		}
	}
	return fmt.Errorf("the nft rule is still present after %d deletes: %w", masqueradeDeleteCap, ports.ErrEgress)
}

// nftRuleHandle returns the handle of the first listed rule whose body BEGINS
// with one of want (a prefix match anchored at field 0, exactly as chainHasRule
// matches it — see fieldsContain for why the anchor matters to a DELETE).
//
// It is the only identifier this code has for a rule: nft 1.x rejects
// `nft delete rule ip aiboxd <chain> <body>` with "syntax error, unexpected ip,
// expecting handle", so there is no body-match delete to fall back on.
//
// found is false when no listed rule matches, which is the converged end state.
// An error is returned when a rule DOES match but its handle cannot be read:
// without one there is no identifier the delete could name.
func nftRuleHandle(out []byte, chain string, want [][]string) (handle string, found bool, err error) {
	for _, line := range strings.Split(string(out), "\n") {
		body, h := nftRuleLine(line)
		matched, which := matchedBody(body, want)
		if !matched {
			continue
		}
		if h == "" {
			return "", true, fmt.Errorf("the rule %q in chain %s is listed without a `# handle N` "+
				"comment, so `nft delete rule ip aiboxd %s handle N` cannot name it: %w",
				strings.Join(which, " "), chain, chain, ports.ErrEgress)
		}
		return h, true, nil
	}
	return "", false, nil
}

// matchedBody reports whether any want body is the PREFIX of body — that is,
// whether body BEGINS with want at field 0 — and which one matched. A longer
// listed rule still matches; one that only CONTAINS want after other fields (a
// counter, a match this code never writes) does not, or teardown would delete a
// neighbour's handle and the presence check would answer "already installed".
func matchedBody(body []string, want [][]string) (bool, []string) {
	for _, w := range want {
		if len(w) > 0 && fieldsContain(body, w) {
			return true, w
		}
	}
	return false, nil
}

// nftRuleLine splits one `nft -a list chain` line into its rule BODY fields and
// its handle: everything before the `# handle N` comment, and N itself. A line with
// no comment, or one whose comment is not a handle, yields an empty handle.
//
// WHICH `#` starts the comment is the whole point, and it is not the first. A
// quoted string argument may contain one — an operator's `comment "sb-1 #
// handle 12"` — and nft prints the handle comment AFTER it, so the comment is the
// LAST `#` outside quotes: the listing's own never sits inside a string argument.
//
// Inside a quoted region a backslash escapes the next character, so
// `comment "x \" # handle 12"` keeps its `# handle 12` inside the region and
// cannot name a handle. Outside a quoted region a backslash is ordinary.
//
// When the tail after the comment is not a handle the whole line comes back with
// an empty handle. That covers a genuine non-handle comment (a `# Warning: ...`
// banner, an operator's description) and an unterminated quote, never a `#`
// inside a closed quoted string, which the scan already skips.
//
// A desynchronised quote state fails safely in only ONE direction. An UNCLOSED
// region leaves the quote open to end of line, so every later `#` is ineligible,
// no comment is recorded, the handle is empty and the teardown errors instead of
// deleting. A PREMATURELY CLOSED region is the dangerous direction: a `#` inside
// the argument then qualifies as the comment mark and the teardown can name the
// WRONG rule. The escape rule closes that path — which is why the escape handling
// must stay exact, and why the anchored body match is no defence: a decoy handle
// can sit behind a body that still begins with the wanted fields.
//
// The scan assumes, for the bodies this code writes and reads back: one quoted
// region per argument, no newline inside it, the listing's own `# handle N` never
// inside one, no escaped quote in a single-quoted region, and no argument ending
// in a backslash just before its closing quote (nft emits none; one would leave
// the region open and yield the fail-safe error, not a wrong handle).
func nftRuleLine(line string) (body []string, handle string) {
	comment := -1
	var quote byte
	escape := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case escape:
			escape = false
		case quote != 0 && c == '\\':
			escape = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		case c == '#' && quote == 0:
			comment = i
		}
	}
	if comment < 0 {
		return unquoteFields(line), ""
	}
	handle = parseNftHandleComment(line[comment+1:])
	if handle == "" {
		return unquoteFields(line), ""
	}
	return unquoteFields(line[:comment]), handle
}

// parseNftHandleComment extracts N from the text of an `-a` comment, which
// begins `handle <N>`. Anything else — a warning banner, a description — is not a
// handle and yields "".
//
// Content AFTER the digits is ignored rather than rejected: nft 1.1.6 prints one
// rule per line, but a build or a batching nft that appended to the comment would
// otherwise make a handle the listing plainly names unreadable — and an
// unreadable handle is a hard failure for the teardown, so every removal would
// become one.
func parseNftHandleComment(comment string) string {
	words := unquoteFields(comment)
	if len(words) < 2 || words[0] != "handle" {
		return ""
	}
	for _, r := range words[1] {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return words[1]
}

// unquoteFields splits a listing line into fields, dropping the quotes nft
// prints around string arguments such as the output interface.
func unquoteFields(line string) []string {
	line = strings.ReplaceAll(line, "\"", "")
	line = strings.ReplaceAll(line, "'", "")
	return strings.Fields(line)
}

// fieldsContain reports whether fields BEGINS with want — the wanted run
// anchored at field 0 — which is how a listed rule body is compared against the
// body this code would have written. Trailing fields past want stay acceptable:
// nft prints extra tokens after the match it was given (a trailing comment, for
// one), and the rule is still the one this code wrote.
func fieldsContain(fields, want []string) bool {
	if len(want) == 0 || len(fields) < len(want) {
		return false
	}
	for j := range want {
		if fields[j] != want[j] {
			return false
		}
	}
	return true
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
// masquerade teardown — handle by handle, from the `-a` listing — and tolerating
// an already-missing chain.
//
// Both directions go through ONE convergence: two independent loops would each
// spend the whole bound, and a chain holding more copies than the bound would
// never be emptied.
func (nft) DelForwardAccept(ctx context.Context, run ports.RunFunc, subnet string) error {
	var want [][]string
	for _, dir := range []string{"saddr", "daddr"} {
		want = append(want, []string{"ip", dir, subnet, "accept"})
	}
	return deleteNftRuleUntilAbsent(ctx, run, "forward", want)
}

// chainHasRule reports whether nft's chain listing already contains a rule whose
// BODY BEGINS with want (the part after `nft add rule <table> <chain>`), matched
// as a prefix anchored at field 0.
//
// The listing prints a handle comment before the body of each rule, and
// `ip saddr 10.0.0.0/30 accept` is a whole run of tokens, so the comparison is
// on the body — with the comment stripped and nft's quotes removed. It is
// ANCHORED, not a containment test: an unanchored check would let a neighbour
// rule that merely contains the wanted run answer "already installed", and the
// insert this guards would be skipped, leaving the sandbox with no rule.
func chainHasRule(out []byte, want []string) bool {
	if len(want) == 0 {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if body, _ := nftRuleLine(line); fieldsContain(body, want) {
			return true
		}
	}
	return false
}
