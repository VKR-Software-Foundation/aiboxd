package firewall

import (
	"context"
	"fmt"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// confirmedAbsent is what a delete's "already gone" classification is worth once
// it has been checked against the host's state: nothing, until the state agrees.
//
// IsRuleGone reads a MESSAGE, and a message names no rule. nft 1.x has no
// body-match delete, so a HANDLE is a rule's only identifier, and a delete of
// handle N that fails with an ENOENT-flavoured message cannot be told apart, from
// the words alone, from a concurrent teardown, a reconcile sweep, or a handle
// renumbered between the listing and the delete. Treating the classification as
// convergence let a teardown return nil with the wanted rule still in the table,
// and `stop` then exited 0 and reported the sandbox stopped with its masquerade
// rule installed.
type confirmedAbsent int

const (
	// absentConfirmed means the host was re-read and the wanted rule is not
	// there: the end state the caller asked for.
	absentConfirmed confirmedAbsent = iota
	// stillPresentConfirmed means the host was re-read and a wanted rule IS
	// there. The classification was wrong for this rule, so the caller must
	// retry rather than report success.
	stillPresentConfirmed
	// unknownConfirmed means the state was NEVER ESTABLISHED: the read that
	// would have confirmed the delete failed. It is returned only alongside a
	// non-nil error, and it is deliberately not one of the other two — "retry"
	// and "converged" are both answers the host did not give.
	unknownConfirmed
)

// confirmNftAbsent re-lists chain and reports whether any of want is still
// listed. It is the confirmation for the nft teardown, whose delete names a
// HANDLE rather than a body: after a delete that reported the rule gone, the
// chain — not the message — says whether the rule went.
//
// It reuses nftRuleHandle, so a body that survived under a NEW handle is found
// and reported as still present, and a matching body listed with no readable
// handle is returned as an error rather than as absence. A missing chain is
// absence: a chain that does not exist cannot hold the rule.
//
// CONTRACT: an error carries unknownConfirmed, never a claim about the rule.
// IsRuleGone was satisfied for the delete AND the re-read did not succeed, so the
// state was never established. Callers still check the error FIRST — that is what
// makes a failure a failure — but the state no longer contradicts the error, so a
// caller that reversed the two would read "unknown", not "the rule survived".
func confirmNftAbsent(ctx context.Context, run ports.RunFunc, chain string, want [][]string) (confirmedAbsent, error) {
	out, err := listChain(ctx, run, chain)
	if err != nil {
		if IsRuleGone(err) {
			return absentConfirmed, nil
		}
		return unknownConfirmed, err
	}
	_, found, herr := nftRuleHandle(out, chain, want)
	if herr != nil {
		return unknownConfirmed, herr
	}
	if found {
		return stillPresentConfirmed, nil
	}
	return absentConfirmed, nil
}

// confirmNftExhausted is the post-loop check of the nft teardown: the bound is
// spent, and the chain is asked ONCE more whether any wanted body is left.
//
// The delete of one handle is only visible on the NEXT listing, so a chain
// holding exactly masqueradeDeleteCap copies converges on the LAST delete the
// bound allows and the loop exits before a listing can say so — at exactly the
// cap every copy was gone, ZERO was left, and the exhausted bound still reported
// "still present". Asking here separates "the bound ran out with the rule gone"
// from "the bound ran out with the rule still there".
//
// It reuses confirmNftAbsent, so a body that survived under a NEW handle is still
// found, a missing chain is absence, and a listing that fails for a real reason is
// returned as an error rather than read as convergence. The still-present error is
// the caller's to word, so this returns only the state and any read failure.
func confirmNftExhausted(ctx context.Context, run ports.RunFunc, chain string, want [][]string) (confirmedAbsent, error) {
	return confirmNftAbsent(ctx, run, chain, want)
}

// confirmNftBoundSpent is the exhausted-bound verdict for the nft delete loop: it
// returns nil when the chain holds no wanted body any more, and the loop's own
// still-present error (wrapping ports.ErrEgress) when one survived.
//
// It exists so the loop body stays a delete loop: the off-by-one fix is a
// post-loop re-read, and keeping that read here means nft.go gains no lines —
// its 350-line cap would otherwise have to be paid for out of the doc comments
// that state the delete contract.
func confirmNftBoundSpent(ctx context.Context, run ports.RunFunc, chain string, want [][]string) error {
	state, cerr := confirmNftExhausted(ctx, run, chain, want)
	if cerr != nil {
		return cerr
	}
	if state == absentConfirmed {
		return nil
	}
	return fmt.Errorf("the nft rule is still present after %d deletes: %w", masqueradeDeleteCap, ports.ErrEgress)
}

// confirmIptablesAbsent re-runs the presence probe and reports whether the rule
// is gone. It is the confirmation for the iptables teardown, whose delete has no
// handle to re-check: `-D` reports "Bad rule" by design for a rule that is not
// in the chain, so the probe is the only state there is to re-read.
//
// A probe that SUCCEEDS means at least one copy is still present; only a probe
// that reports the rule gone confirms absence, and any other failure is returned
// as an error rather than read as convergence.
//
// CONTRACT: an error carries unknownConfirmed, never a claim about the rule,
// since the probe failed for a reason other than a gone classification. Callers
// still check the error FIRST — that is what makes a failure a failure — but the
// state no longer contradicts the error.
func confirmIptablesAbsent(ctx context.Context, run ports.RunFunc, check []string) (confirmedAbsent, error) {
	if _, err := run(ctx, check); err != nil {
		if IsRuleGone(err) {
			return absentConfirmed, nil
		}
		return unknownConfirmed, err
	}
	return stillPresentConfirmed, nil
}
