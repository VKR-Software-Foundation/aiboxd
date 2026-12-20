package daemonverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"errors"
	"fmt"
	"io"

	"aiboxd/internal/delivery/client"
)

// This file is the two verbs that address a DETACHED command: `stdin`, which
// feeds its pipe, and `logs`, which replays what it wrote.
//
// They exist as a pair because a detached command is otherwise write-only: `exec
// -detach` prints an id and returns, and without these two the operator's only
// route to the process was curl against the same session. The ROUTES are the
// SDK's: POST .../cmd/{id}/stdin and GET .../cmd/{id}/logs.
//
// THE OUTPUT CONVENTIONS ARE THE FAMILY'S (daemonverbs.go:33-38), with one
// difference each, and it is a difference in what the stream CARRIES rather than
// in the shape:
//
//	stdin  stdout is empty and the byte count is confirmation on stderr, because
//	       the number is what happened, not what was asked for
//	logs   stdout carries the command's own output, split from the recorded
//	       {stream,data} records; -json is the raw NDJSON for a re-parser
//
// THE STDIN READER IS A PARAMETER, not os.Stdin read inside the body. A test
// cannot hand the process a second stdin, so a body that reached for the global
// would be provable only by piping into a subprocess. It is threaded from the
// dispatch site, where the real one is.

// stdinCmd is `aiboxd stdin NAME CMDID`: feed stdin to a detached command whose
// stdin was attached at start, then close the pipe (unless -no-close).
//
// -no-close is the field, not a convenience: a command fed in several
// invocations must not see EOF between them, and a close after the first chunk
// is what would end it.
func stdinStreamCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("stdin", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("stdin"))
		return options.ExitOK
	}
	if len(inv.args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd stdin NAME CMDID")))
	}
	name, cmdID := inv.args[0], inv.args[1]

	sessionID, err := currentSession(context.Background(), inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}

	res, err := inv.client.Stdin(context.Background(), sessionID, cmdID, stdin,
		client.StdinOptions{Close: !inv.flags.noClose})
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := options.WriteJSON(stdout, res); err != nil {
			return daemonFail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintf(stderr, "wrote %d bytes to %s %s\n", res.BytesWritten, name, cmdID)
	return options.ExitOK
}

// logsCmd is `aiboxd logs NAME CMDID`: replay a detached command's recorded
// output to this process's streams.
//
// -json writes the records VERBATIM. That is not a second rendering of the same
// data: a script that re-parses them wants the daemon's bytes, including the
// stream field's spelling, and a re-encode through this side's types would
// silently drop any field the client's struct does not model.
func logsStreamCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("logs", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("logs"))
		return options.ExitOK
	}
	if len(inv.args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd logs NAME CMDID")))
	}
	name, cmdID := inv.args[0], inv.args[1]

	sessionID, err := currentSession(context.Background(), inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.json {
		if err := inv.client.LogsRaw(context.Background(), sessionID, cmdID, stdout); err != nil {
			return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
		}
		return options.ExitOK
	}
	if err := inv.client.Logs(context.Background(), sessionID, cmdID, stdout, stderr); err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	return options.ExitOK
}
