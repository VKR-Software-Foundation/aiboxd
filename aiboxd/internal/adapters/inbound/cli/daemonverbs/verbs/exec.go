package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"

	wireclient "aiboxd/internal/adapters/outbound/client"
)

// --- exec ---------------------------------------------------------------------

// ExecCmd is `aiboxd exec NAME -- CMD [ARG...]`: run a command in the sandbox's
// CURRENT session, streaming its output to this process's.
//
// THE PROCESS STATUS IS THE COMMAND'S, which is why the family's 0/1/2 does not
// describe this verb (execExitStatus). A failure to REACH the command can only be
// told apart by its message, and the message is written to stderr — the same
// trade-off `sandbox exec` makes, for the same reason: a pipeline reads the exit
// code, and remapping the guest's would make `sh -c 'exit 7'` report a status that
// is not the guest's.
func ExecCmd(args []string, stdout, stderr io.Writer) int {
	return ExecCmdAs("exec", args, stdout, stderr)
}

// ExecCmdAs is ExecCmd under the verb key verb.
func ExecCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	// -stdin and -json only mean something with -detach: the foreground form
	// streams the command's output and carries no stdin back to the guest, so a
	// bare -stdin or a bare -json is a usage mistake rather than a silent no-op.
	if inv.Flags.AttachStdin && !inv.Flags.Detach {
		return options.ExitFor(stderr, options.UsageErr(errors.New(
			verb+" -stdin only applies to a detached command; add -detach")))
	}
	if inv.Flags.JSON && !inv.Flags.Detach {
		return options.ExitFor(stderr, options.UsageErr(errors.New(
			verb+" -json only applies to a detached command; add -detach")))
	}
	if len(inv.Args) < 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME -- CMD [ARG...]")))
	}
	name, argv := inv.Args[0], inv.Args[1:]

	if inv.Flags.Detach {
		return execDetached(inv, name, argv, stdout, stderr)
	}
	return execForeground(inv, name, argv, stdout, stderr)
}

// execDetached is `exec -detach`: start the command and return at once.
//
// STDOUT IS THE COMMAND ID ALONE so `id=$(aiboxd exec -detach sb-1 -- cmd)` works;
// the human `started ...` line goes to stderr, matching `create`.
func execDetached(inv *flags.Invocation, name string, argv []string, stdout, stderr io.Writer) int {
	ctx := context.Background()
	sessionID, err := client.CurrentSession(ctx, inv, name)
	if err != nil {
		return Fail(stderr, err)
	}
	cmd, err := inv.Client.StartDetached(ctx, sessionID, argv, inv.Flags.AttachStdin)
	if err != nil {
		// A 410 sandbox_stopped is the one refusal this verb answers by
		// resuming — once — and retrying against the new epoch. A resume that
		// is itself refused replaces err with the DAEMON'S refusal, so the
		// operator reads why the sandbox cannot come back rather than the stale
		// 410. See resumeIfStopped for why it is bounded and why only this code.
		if resumedID, ok, rerr := resumeIfStopped(ctx, inv, name, err); rerr != nil {
			err = rerr
		} else if ok {
			sessionID = resumedID
			cmd, err = inv.Client.StartDetached(ctx, sessionID, argv, inv.Flags.AttachStdin)
		}
		if err != nil {
			return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
		}
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, cmd); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintln(stdout, cmd.ID)
	fmt.Fprintf(stderr, "started %s in %s\n", cmd.ID, name)
	return options.ExitOK
}

// execForeground is `exec NAME -- CMD [ARG...]`: run the command in the sandbox's
// CURRENT session, streaming its output to this process's.
//
// THE PROCESS STATUS IS THE COMMAND'S, which is why the family's 0/1/2 does not
// describe this verb (execExitStatus). A failure to REACH the command can only be
// told apart by its message, and the message is written to stderr — the same
// trade-off `sandbox exec` makes, for the same reason: a pipeline reads the exit
// code, and remapping the guest's would make `sh -c 'exit 7'` report a status that
// is not the guest's.
func execForeground(inv *flags.Invocation, name string, argv []string, stdout, stderr io.Writer) int {
	ctx := context.Background()
	sessionID, err := client.CurrentSession(ctx, inv, name)
	if err != nil {
		return Fail(stderr, err)
	}
	code, err := inv.Client.Exec(ctx, sessionID, argv, stdout, stderr)
	if err != nil {
		// A 410 sandbox_stopped is the one refusal this verb answers by
		// resuming — once — and retrying against the new epoch. The retry is
		// what makes `aiboxd exec` work on a stopped sandbox without the
		// operator first running `aiboxd start`. A resume that is itself
		// refused replaces err with the DAEMON'S refusal (409
		// sandbox_not_resumable and the like), so the operator reads the reason
		// the sandbox cannot come back rather than the stale 410.
		if resumedID, ok, rerr := resumeIfStopped(ctx, inv, name, err); rerr != nil {
			err = rerr
		} else if ok {
			code, err = inv.Client.Exec(ctx, resumedID, argv, stdout, stderr)
		}
		if err != nil {
			fmt.Fprintf(stderr, "FAILED: %v\n", client.PresentError(client.WithCredentialHint(err, inv.TokenPath)))
			// The command may still have run and produced an exit code; the
			// client returns -1 when it could not be learned. Only a real code
			// is passed on.
			if code >= 0 {
				return code
			}
			return options.ExitFail
		}
	}
	return code
}

// resumeIfStopped attempts the ONE automatic resume an exec performs: if err is
// the 410 sandbox_stopped the session routes answer, it resumes the sandbox and
// returns the NEW session id with true. Every other error is not this verb's
// business: the retry is off and the id empty, so the caller reports it as it came.
//
// A REFUSED RESUME IS NOT A NON-EVENT. When the resume ITSELF fails — 409
// sandbox_not_resumable because the stop discarded the disk, 404 for a name that
// went away, 422 for a sandbox still installing — the daemon's own error is
// returned instead of the stale 410, and the command is NOT retried. That is the
// difference an operator acts on: "sandbox_not_resumable" is a fact, while
// "sandbox_stopped: resume it or create a new one" invites the retry the daemon
// has just refused. startCmd reports the same refusal verbatim; exec must not
// tell a different story about the same daemon.
//
// A non-empty id with true means "a new session was minted, retry against it". An
// error means "do not retry, report this" — the two outcomes are distinguished by
// the id, never by `ok`, so a caller that ignored the bool could not retry into a
// session that does not exist.
//
// # Why exactly once, and why only this code
//
// 410 sandbox_stopped is the SDK's withResume signal, and the CLI is the same
// client: an operator typing `aiboxd exec sb-1 -- make` after a stop must not
// have to remember `aiboxd start` first. But a blind retry loops: a client that
// answers 410 with another 410 spins forever. So the retry happens ONCE, and only
// when the signal is exactly this pair:
//
//   - 409 sandbox_not_resumable means the stop discarded the disk; resuming
//     would fail the same way, so the DAEMON'S refusal is reported and the
//     command is not retried.
//   - 409 sandbox_not_ready and 500s are not the daemon saying "resume me".
//   - A resume that ITSELF fails is reported rather than retried.
//
// The retried command then runs against the returned id — the new boot — and a
// second 410 is reported, not resumed again: a daemon that refuses a session it
// just minted has a defect, and looping would hide it as a hang.
func resumeIfStopped(ctx context.Context, inv *flags.Invocation, name string, err error) (string, bool, error) {
	if !errors.Is(err, &wireclient.Error{Code: wireclient.CodeSandboxStopped}) {
		return "", false, nil
	}
	sb, _, rerr := inv.Client.Resume(ctx, name)
	if rerr != nil {
		// The daemon REFUSED the resume. Its error is what the caller must
		// report: keeping the stale 410 would quote the previous answer to a
		// question the daemon has since answered differently.
		return "", false, rerr
	}
	if sb.CurrentSessionID == "" {
		return "", false, fmt.Errorf("resumed %s but the daemon reported no current "+
			"session, so there is nothing to retry against", name)
	}
	return sb.CurrentSessionID, true, nil
}
