package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"errors"
	"fmt"
)

// This file is the two DOMAIN verbs that change state, `sandbox stop` and
// `sandbox help`.
//
// They are together because both are short and both answer from the repo rather
// than through a use case: stop looks the name up first, and help looks the verb
// up in the dispatch TABLE.

// runSandboxStop stops one sandbox and prints the stopped record.
func runSandboxStop(ctx context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) != 1 {
		return options.ExitUsage, options.UsageErr(errors.New("aiboxd sandbox stop NAME"))
	}
	// THE NAME IS ANSWERED FROM THE REPO FIRST. Invoking the use case for an id
	// this process does not hold would acquire the sandbox lock and build a handle
	// for a sandbox nobody created, and the answer would be an accident of the
	// wiring rather than the not-found the repo already knows. A hit means the
	// sandbox exists AND has the deps to be torn down, which is what the seam
	// proves before the use case runs.
	if _, err := inv.repo.Get(inv.args[0]); err != nil {
		return options.ExitFail, err
	}
	if inv.stopSandbox == nil {
		return options.ExitFail, errors.New("aiboxd sandbox stop has no use case bound")
	}
	if err := inv.stopSandbox(ctx, inv.args[0]); err != nil {
		return options.ExitFail, err
	}
	sb, err := inv.repo.Get(inv.args[0])
	if err != nil {
		return options.ExitFail, err
	}
	if inv.json {
		if err := writeJSON(inv.stdout, recordOf(sb)); err != nil {
			return options.ExitFail, err
		}
		return options.ExitOK, nil
	}
	fmt.Fprintf(inv.stderr, "stopped %s: state=%s\n", sb.ID(), sb.State())
	return options.ExitOK, nil
}

// runSandboxHelp prints the group page, or one verb's page.
//
// It is reachable as a verb (`sandbox help [VERB]`); sandboxDispatch answers
// `help` before an invocation is built, because a page needs no backend, and this
// body is what a direct call (a test, or `help` reached through the table) gets.
// The verb is checked against the TABLE, so a verb that is dispatched is one that
// can be asked about.
func runSandboxHelp(_ context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) == 0 {
		fmt.Fprint(inv.stdout, GroupUsage())
		return options.ExitOK, nil
	}
	if len(inv.args) > 1 {
		return options.ExitUsage, options.UsageErr(errors.New("aiboxd sandbox help [VERB]"))
	}
	if _, ok := sandboxVerbs[inv.args[0]]; !ok {
		return options.ExitUsage, options.UsageErr(fmt.Errorf("no such sandbox verb %q", inv.args[0]))
	}
	fmt.Fprint(inv.stdout, sandboxVerbUsage(inv.args[0]))
	return options.ExitOK, nil
}
