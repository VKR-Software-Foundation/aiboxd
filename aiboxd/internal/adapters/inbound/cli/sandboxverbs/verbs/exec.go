package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	cmdp "aiboxd/internal/domain/command"
)

// This file is the `sandbox exec` verb plus the argv splitting every exec-shaped
// command shares.
//
// The split lives here because it is exec's own seam: the separator rule, the
// "which token is the name" rule and the exit-code passthrough are one contract,
// and the top-level `exec` verb uses splitExecArgsWithFlags/lastPositionalWith
// with its own flag set. Keeping them beside the verb that motivated them keeps
// that contract in one place.

// RunExec runs one command in a sandbox and passes the guest's exit code
// through unchanged.
func RunExec(ctx context.Context, inv *invoke.Invocation) (int, error) {
	if len(inv.Args) == 0 {
		return options.ExitUsage, options.UsageErr(errors.New("aiboxd sandbox exec NAME -- CMD [ARG...]"))
	}
	name, argv := inv.Args[0], inv.Args[1:]
	stream, err := cmdp.NewRunCommand(*inv.CmdDeps, inv.Repo).RunCommand(ctx, name, commandFrom(argv))
	if err != nil {
		// A Start-time error: the command never ran, so there is no exit code to
		// pass through. This is the one path that is the CLI's own failure.
		return options.ExitFail, err
	}

	// The exit code is fetched CONCURRENTLY, so a guest that exits while the
	// readers are still draining cannot delay the readers behind a Wait that
	// outlives its output. Wait's ctx bounds the caller's patience, not the guest.
	type waitResult struct {
		code int
		err  error
	}
	waited := make(chan waitResult, 1)
	go func() {
		res, err := stream.Wait(ctx)
		waited <- waitResult{code: int(res.ExitCode), err: err}
	}()

	// TWO readers and ONE writer is what the port describes. Each reader can only
	// write its own stream and can only be blocked by that stream's own writer, so
	// neither stream starves the other, and chunks arrive in their channel's order.
	writeErrs := make(chan error, 2)
	go writeChunks(inv.Stdout, stream.Stdout(), writeErrs)
	go writeChunks(inv.Stderr, stream.Stderr(), writeErrs)

	for range 2 {
		if err := <-writeErrs; err != nil {
			return options.ExitFail, err
		}
	}

	w := <-waited
	if w.err != nil {
		// The exit code could not be obtained, so there is nothing to pass through
		// and the CLI reports its own failure rather than inventing a code.
		return options.ExitFail, fmt.Errorf("wait for the guest command: %w", w.err)
	}
	// THE GUEST'S CODE, UNCHANGED. There is no >>8 and no clamping: a guest that
	// exited 255 makes this process exit 255.
	return w.code, nil
}

// writeChunks forwards one stream's chunks to w until the channel closes, then
// reports the first write error (or nil for a clean end of stream) on done.
//
// It is the write half of the drain, one goroutine per stream: the port says the
// channels are read concurrently so neither starves the other
// (internal/domain/command/ports/exec_stream.go:36-42), and a single goroutine ranging over both would be
// exactly the serialisation this verb exists to stop doing.
func writeChunks(w io.Writer, chunks <-chan []byte, done chan<- error) {
	for chunk := range chunks {
		if _, err := w.Write(chunk); err != nil {
			// Drain the rest without writing: the adapter closes the channel, and
			// leaving it unread would hold the pump open.
			for range chunks {
			}
			done <- err
			return
		}
	}
	done <- nil
}

// wantsHelp reports whether argv asks for a page: -h or -help, in any spelling.
//
// It is read BEFORE the flags are parsed, in one place only (splitExecArgs), and
// only to decide whether the `--` separator is required. The policy that a page is
// answered only after the other flags are parsed is kept by invoke.New,
// which parses them regardless of this answer.
func wantsHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "-h", "--h", "-help", "--help":
			return true
		}
	}
	return false
}

// lastPositional reports which token of a head would be the flag package's one
// remaining argument, and returns the head WITHOUT it, ready for parsing, using
// the sandbox GROUP's flags.
func lastPositional(head []string) (name string, rest []string, err error) {
	fs, _ := flags.GroupFlagSet()
	return options.LastPositionalWith(fs, head)
}

// commandFrom is the guest command for an argv.
func commandFrom(argv []string) cmdp.Command {
	return cmdp.Command{Path: argv[0], Args: argv[1:]}
}
