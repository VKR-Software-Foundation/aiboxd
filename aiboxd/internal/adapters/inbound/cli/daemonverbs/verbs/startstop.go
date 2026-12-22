package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"
)

// --- start --------------------------------------------------------------------

// StartCmd is `aiboxd start NAME`: resume a stopped sandbox on the running
// daemon and print its new session id.
//
// STDOUT IS THE NEW SESSION ID ALONE, matching `create`, so
// `sid=$(aiboxd start sb-1)` works. The human line goes to stderr.
//
// A RESUME OF A RUNNING SANDBOX IS NOT AN ERROR. The daemon answers 200 with
// resumed:false, which is the same idempotence `stop` has: the verb asks for
// "this sandbox is serving" and a running one already is. Exiting 1 there would
// make `aiboxd start` unusable in a script that does not first check the state.
//
// A REFUSAL IS THE DAEMON'S CODE (409 sandbox_not_resumable when the stop
// discarded the disk), reported verbatim: an operator acts on "not resumable",
// not on "start failed".
func StartCmd(args []string, stdout, stderr io.Writer) int {
	return StartCmdAs("start", args, stdout, stderr)
}

// StartCmdAs is StartCmd under the verb key verb.
func StartCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	if len(inv.Args) != 1 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME")))
	}
	name := inv.Args[0]

	sb, resumed, err := inv.Client.Resume(context.Background(), name)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, sb); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintln(stdout, sb.CurrentSessionID)
	if resumed {
		fmt.Fprintf(stderr, "resumed %s as %s\n", name, sb.CurrentSessionID)
	} else {
		fmt.Fprintf(stderr, "%s is already running as %s\n", name, sb.CurrentSessionID)
	}
	return options.ExitOK
}

// --- stop ---------------------------------------------------------------------

// StopCmd is `aiboxd stop NAME`: stop the sandbox's current session.
//
// STDOUT IS EMPTY in the human path — a stop is state a script re-runs, and the id
// it already knows is not data. `stopped ...` is confirmation for the person and
// goes to stderr.
func StopCmd(args []string, stdout, stderr io.Writer) int {
	return StopCmdAs("stop", args, stdout, stderr)
}

// StopCmdAs is StopCmd under the verb key verb.
func StopCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	if len(inv.Args) != 1 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME")))
	}
	name := inv.Args[0]

	sb, err := inv.Client.Get(context.Background(), name)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if sb.CurrentSessionID == "" {
		return Fail(stderr, fmt.Errorf("sandbox %s has no current session, so there is "+
			"nothing to stop", name))
	}
	sess, err := inv.Client.StopResult(context.Background(), sb.CurrentSessionID)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, sess.Session); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintf(stderr, "stopped %s: session=%s status=%s%s\n", name, sess.Session.ID,
		sess.Session.Status, sessionSnapshotSuffix(sess.Session))
	return options.ExitOK
}

// --- dispatch -----------------------------------------------------------------

// Fail prints err the stack's way and returns the exit code: 2 when the
// COMMAND LINE was wrong, 1 when the command ran and failed.
//
// A daemon domain refusal prints as `code: message`, so an operator acts on
// `sandbox_not_found: ...` rather than an HTTP status; transport/protocol
// failures are translated by client.PresentError so raw router and HTTP
// details never reach the operator.
func Fail(stderr io.Writer, err error) int {
	return options.ExitFor(stderr, client.PresentError(err))
}
