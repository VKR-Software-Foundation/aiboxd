package daemonverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

// This file is the GUEST-PATH FACTS `aiboxd fs` enforces: how a client PATH is
// cleaned, how a host path is made relative to the invocation's cwd, how a mode
// string is parsed, and the bounded read.
//
// They are separate from the verb bodies because each is a RULE rather than a
// request — the slash semantics of a guest path are the part of `fs` an operator
// can be surprised by, and they are worth checking without a daemon.

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("content is over the %d byte limit", limit)
	}
	return b, nil
}

// --- read ---------------------------------------------------------------------

// fsReadBody is `aiboxd fs read NAME PATH`: copy PATH to this process's stdout.
//
// STDOUT CARRIES THE FILE'S BYTES AND NOTHING ELSE: no trailing newline is
// added, because `aiboxd fs read ... > local` must reproduce the guest's file
// byte for byte, and a JSON document with an extra \n is a different document.
// A failure leaves stdout EMPTY, which is why the bytes are copied only after
// the route answered.
func fsReadBody(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("fs read", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("fs read"))
		return options.ExitOK
	}
	if len(inv.args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd fs read NAME PATH")))
	}
	name, guestPath := inv.args[0], inv.args[1]

	cleanPath, cleanCwd, err := fsTarget(guestPath, inv.flags.cwd)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}

	sessionID, err := currentSession(context.Background(), inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	rc, err := inv.client.ReadFile(context.Background(), sessionID, cleanPath, cleanCwd)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	defer rc.Close()
	if _, err := io.Copy(stdout, rc); err != nil {
		return daemonFail(stderr, fmt.Errorf("copy %s: %w", guestPath, err))
	}
	return options.ExitOK
}

// --- mkdir --------------------------------------------------------------------

// fsMkdirBody is `aiboxd fs mkdir NAME PATH`: create PATH and any missing
// parents in the sandbox. A second call on an existing directory succeeds, which
// is the route's own promise rather than something this side adds.
func fsMkdirBody(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("fs mkdir", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("fs mkdir"))
		return options.ExitOK
	}
	if len(inv.args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd fs mkdir NAME PATH")))
	}
	name, guestPath := inv.args[0], inv.args[1]

	cleanPath, cleanCwd, err := fsTarget(guestPath, inv.flags.cwd)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}

	sessionID, err := currentSession(context.Background(), inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if err := inv.client.Mkdir(context.Background(), sessionID, cleanPath, cleanCwd); err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	fmt.Fprintf(stderr, "created %s in %s\n", guestPath, name)
	return options.ExitOK
}

// fsTarget is the (PATH, cwd) pair for `fs read` and `fs mkdir`, applying the
// -cwd rules the file header states. Both routes take the pair as two fields
// with no archive entry, so a PATH under -cwd is sent ABSOLUTE rather than
// relative: the daemon's own join is what the operator would get from a shell.
//
// A RELATIVE PATH WITH NO -cwd IS REFUSED, because this route refuses it too:
// handlers_fs_read_mkdir.go:285-289 answers an empty base with 400 "cwd is
// required for a relative path". An absolute PATH with no -cwd is accepted as
// is, which is how the server's cwd-less form is spelled.
//
// The returned cwd is EMPTY only for an absolute PATH with no -cwd, where the
// route does not read it at all.
func fsTarget(guestPath, cwd string) (cleanPath, cleanCwd string, err error) {
	if cwd != "" && !path.IsAbs(cwd) {
		return "", "", fmt.Errorf("-cwd %q must be absolute", cwd)
	}
	cleanCwd = cleanCwdOrEmpty(cwd)
	if path.IsAbs(guestPath) {
		clean := path.Clean(guestPath)
		if cwd != "" {
			if _, ok := fsRelativeTo(clean, cleanCwd); !ok {
				return "", "", fmt.Errorf("path %q is not inside -cwd %q", guestPath, cwd)
			}
		}
		return clean, cleanCwd, nil
	}
	if cwd == "" {
		return "", "", fmt.Errorf("path %q is relative; pass an absolute PATH or -cwd",
			guestPath)
	}
	clean := path.Clean(guestPath)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", "", fmt.Errorf("path %q escapes -cwd %q", guestPath, cwd)
	}
	return path.Join(cleanCwd, clean), cleanCwd, nil
}
