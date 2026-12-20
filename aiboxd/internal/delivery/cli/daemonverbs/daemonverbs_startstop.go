package daemonverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"errors"
	"fmt"
	"io"
)

// --- start --------------------------------------------------------------------

// startCmd is `aiboxd start NAME`: resume a stopped sandbox on the running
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
func startCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("start", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("start"))
		return options.ExitOK
	}
	if len(inv.args) != 1 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd start NAME")))
	}
	name := inv.args[0]

	sb, resumed, err := inv.client.Resume(context.Background(), name)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := options.WriteJSON(stdout, sb); err != nil {
			return daemonFail(stderr, err)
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

// stopCmd is `aiboxd stop NAME`: stop the sandbox's current session.
//
// STDOUT IS EMPTY in the human path — a stop is state a script re-runs, and the id
// it already knows is not data. `stopped ...` is confirmation for the person and
// goes to stderr.
func stopCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("stop", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("stop"))
		return options.ExitOK
	}
	if len(inv.args) != 1 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd stop NAME")))
	}
	name := inv.args[0]

	sb, err := inv.client.Get(context.Background(), name)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if sb.CurrentSessionID == "" {
		return daemonFail(stderr, fmt.Errorf("sandbox %s has no current session, so there is "+
			"nothing to stop", name))
	}
	sess, err := inv.client.StopResult(context.Background(), sb.CurrentSessionID)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := options.WriteJSON(stdout, sess.Session); err != nil {
			return daemonFail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintf(stderr, "stopped %s: session=%s status=%s%s\n", name, sess.Session.ID,
		sess.Session.Status, sessionSnapshotSuffix(sess.Session))
	return options.ExitOK
}

// --- dispatch -----------------------------------------------------------------

// daemonFail prints err the stack's way and returns the exit code: 2 when the
// COMMAND LINE was wrong, 1 when the command ran and failed.
//
// A *client.Error prints as `code: message` through its own Error(), so a
// refusal names the daemon's code rather than the HTTP status: `sandbox_not_found:
// ...` is something an operator can act on, `400 Bad Request` is not.
func daemonFail(stderr io.Writer, err error) int {
	return options.ExitFor(stderr, err)
}

// execExitStatus is `exec`'s EXIT STATUS block: the command's own status, passed
// through, plus the one number this side reserves, plus what -detach changes.
//
// It REPLACES the family's three lines rather than extending them, because a page
// printing "1 the command failed" beside a pass-through 0-255 would quote a rule
// the verb does not follow.
//
// The -detach row is separate because it is a different MEANING of exit 0: with
// -detach the verb returns as soon as the command starts, so 0 says "started",
// not "succeeded" — the command's own status is never awaited (See execDetached).
var execExitStatus = []string{
	"  0-255  the command's own exit status, passed through unchanged",
	"  1      aiboxd failed before the command could run; the reason is on stderr",
	"  0      with -detach, the command started; its status is not awaited",
}
