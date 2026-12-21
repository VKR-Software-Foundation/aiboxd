package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"

	wireclient "aiboxd/internal/adapters/outbound/client"
)

// This file is the two verbs that address a DETACHED command: `stdin`, which
// feeds its pipe, and `logs`, which replays what it wrote.
//
// They exist as a pair because a detached command is otherwise write-only: `exec
// -detach` prints an id and returns, and without these two the operator's only
// route to the process was curl against the same session. The ROUTES are the
// SDK's: POST .../cmd/{id}/stdin and GET .../cmd/{id}/logs.
//
// THE OUTPUT CONVENTIONS ARE THE FAMILY'S (daemonverbs/flags/flags.go:26-31), with one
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

// StdinCmd is `aiboxd stdin NAME CMDID`: feed stdin to a detached command whose
// stdin was attached at start, then close the pipe (unless -no-close).
//
// -no-close is the field, not a convenience: a command fed in several
// invocations must not see EOF between them, and a close after the first chunk
// is what would end it.
func StdinCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return StdinCmdAs("stdin", args, stdin, stdout, stderr)
}

// StdinCmdAs is StdinCmd under the verb key verb.
func StdinCmdAs(verb string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	if len(inv.Args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME CMDID")))
	}
	name, cmdID := inv.Args[0], inv.Args[1]

	sessionID, err := client.CurrentSession(context.Background(), inv, name)
	if err != nil {
		return Fail(stderr, err)
	}

	res, err := inv.Client.Stdin(context.Background(), sessionID, cmdID, stdin,
		wireclient.StdinOptions{Close: !inv.Flags.NoClose})
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, res); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintf(stderr, "wrote %d bytes to %s %s\n", res.BytesWritten, name, cmdID)
	return options.ExitOK
}

// LogsCmd is `aiboxd logs NAME CMDID`: replay a detached command's recorded
// output to this process's streams.
//
// -json writes the records VERBATIM. That is not a second rendering of the same
// data: a script that re-parses them wants the daemon's bytes, including the
// stream field's spelling, and a re-encode through this side's types would
// silently drop any field the client's struct does not model.
func LogsCmd(args []string, stdout, stderr io.Writer) int {
	return LogsCmdAs("logs", args, stdout, stderr)
}

// LogsCmdAs is LogsCmd under the verb key verb.
func LogsCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	if len(inv.Args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME CMDID")))
	}
	name, cmdID := inv.Args[0], inv.Args[1]

	sessionID, err := client.CurrentSession(context.Background(), inv, name)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.JSON {
		if err := inv.Client.LogsRaw(context.Background(), sessionID, cmdID, stdout); err != nil {
			return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
		}
		return options.ExitOK
	}
	if err := inv.Client.Logs(context.Background(), sessionID, cmdID, stdout, stderr); err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	return options.ExitOK
}
