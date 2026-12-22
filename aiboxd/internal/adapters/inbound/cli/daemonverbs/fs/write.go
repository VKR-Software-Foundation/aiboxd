package fs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"

	wireclient "aiboxd/internal/adapters/outbound/client"
)

// This file is the BODIES of `aiboxd fs write|read|mkdir`: one function per verb,
// each resolving NAME to its current session and then calling the daemon.
//
// They are separate from daemonverbs_fs.go (the group, its flag sets and its pages)
// because a verb body is a request/response pair and the group is a parsing
// decision: a reader changing what `write` sends should not scroll past four help
// pages.

// fsWriteBody is `aiboxd fs write NAME PATH`: upload one local file into the
// sandbox.
//
// THE SOURCE IS READ BEFORE THE SESSION IS RESOLVED, so a missing local file is
// reported without a round trip, and a file over fsWriteLimit is refused before
// a byte of it is buffered. Only the ORDER of the two failures changes, not
// either message.
func fsWriteBody(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation("fs write", args)
	if err != nil {
		return verbs.Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage("fs write"))
		return options.ExitOK
	}
	if len(inv.Args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd fs write NAME PATH")))
	}
	name, guestPath := inv.Args[0], inv.Args[1]

	mode, err := parseFsMode(inv.Flags.Mode)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	base, entry, err := fsWriteTarget(guestPath, inv.Flags.Cwd)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}

	content, err := fsSource(inv.Flags.Source, stdin, fsWriteLimit)
	if err != nil {
		return verbs.Fail(stderr, err)
	}

	sessionID, err := client.CurrentSession(context.Background(), inv, name)
	if err != nil {
		return verbs.Fail(stderr, err)
	}
	files := []wireclient.File{{Name: entry, Mode: mode, Content: content}}
	if err := inv.Client.WriteFiles(context.Background(), sessionID, base, files); err != nil {
		return verbs.Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	// STDOUT IS EMPTY: the operator already knows which path they wrote. The line
	// on stderr is confirmation, including how many bytes landed.
	fmt.Fprintf(stderr, "wrote %s to %s (%d bytes)\n", guestPath, name, len(content))
	return options.ExitOK
}

// fsWriteTarget is the (base, tar entry) pair for PATH under -cwd, applying the
// -cwd rules the file header states. It returns the pair the write route needs,
// or a usage error naming what the route cannot address.
//
// A RELATIVE PATH WITH NO -cwd IS REFUSED rather than passed through: the write
// route rejects an empty x-cwd header (handlers/fs.go:64-74), so sending it would
// turn a command-line mistake into a 400 that names a header. An absolute PATH
// with no -cwd is split into its own directory and name, and a derived entry that
// is not a file name ("/", ".", "..") is refused for the same reason: the tar
// entry it would produce names the base itself, not a file under it.
func fsWriteTarget(guestPath, cwd string) (base, entry string, err error) {
	if cwd != "" && !path.IsAbs(cwd) {
		return "", "", fmt.Errorf("-cwd %q must be absolute", cwd)
	}
	// path.Clean("") is ".", and "." as a base would be a different request from
	// the empty one: empty is how the route says "no base", while "." is a
	// directory literally named dot.
	cleanCwd := cleanCwdOrEmpty(cwd)
	if path.IsAbs(guestPath) {
		clean := path.Clean(guestPath)
		if cwd == "" {
			// No base was named, so the base is PATH's own directory and the
			// entry is its name: the one split that writes exactly PATH.
			dir, name := path.Dir(clean), path.Base(clean)
			if name == "/" || name == "." || name == ".." || strings.HasPrefix(name, "/") {
				return "", "", fmt.Errorf("path %q names a directory; give the file to write",
					guestPath)
			}
			return dir, name, nil
		}
		rel, ok := fsRelativeTo(clean, cleanCwd)
		// "" is the other spelling of "PATH IS the base": fsRelativeTo's base=="/"
		// branch trims the only separator and hands back "". An empty entry is
		// not a harmless no-op downstream — the server path.Cleans it to "." and
		// SKIPS the entry (guestfs.ReadTarGz skips the base entry) while answering success, so the
		// CLI would report a write that never happened.
		if !ok || rel == "" || rel == "." {
			return "", "", fmt.Errorf("path %q is not inside -cwd %q", guestPath, cwd)
		}
		return cleanCwd, rel, nil
	}
	if cwd == "" {
		return "", "", fmt.Errorf("path %q is relative; pass an absolute PATH or -cwd",
			guestPath)
	}
	clean := path.Clean(guestPath)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", "", fmt.Errorf("path %q escapes -cwd %q", guestPath, cwd)
	}
	return cleanCwd, clean, nil
}

// cleanCwdOrEmpty is path.Clean for a -cwd value, keeping "" as "".
//
// It exists because path.Clean("") is ".", and "." is a REAL guest directory
// name: an empty base means "no base was given", which is what an absolute PATH
// with no -cwd carries, not a directory called dot. An empty base is never sent
// beside a relative PATH: both routes refuse that pairing.
func cleanCwdOrEmpty(cwd string) string {
	if cwd == "" {
		return ""
	}
	return path.Clean(cwd)
}

// fsRelativeTo reports whether abs is inside base, and if so its relative form.
// Both are already path.Clean'd absolute paths, so a prefix match on the
// separator-terminated base is the whole check: /a/bc is not inside /a/b.
func fsRelativeTo(abs, base string) (string, bool) {
	if base == "/" {
		return strings.TrimPrefix(abs, "/"), true
	}
	prefix := base + "/"
	if !strings.HasPrefix(abs, prefix) {
		return "", false
	}
	return strings.TrimPrefix(abs, prefix), true
}

// parseFsMode is -mode: an octal file mode, with an optional 0o or 0O prefix and
// bounded at the type bits a file can carry (07777, i.e. mode plus setuid,
// setgid and sticky). Anything else is a usage error rather than a silent 0644.
//
// A SIGN IS REFUSED BEFORE PARSING. strconv.ParseInt accepts a leading "+", so
// "+755" would otherwise pass as 0755 and make the flag's grammar depend on
// ParseInt's rather than on the one this page documents; a leading "-" can never
// be a mode either, and naming both in the refusal is one sentence rather than
// two.
func parseFsMode(text string) (int64, error) {
	if text == "" {
		return 0, fmt.Errorf("-mode must be octal, for example 0755")
	}
	if strings.HasPrefix(text, "+") || strings.HasPrefix(text, "-") {
		return 0, fmt.Errorf("-mode %q must be unsigned octal, for example 0755", text)
	}
	mode, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimPrefix(text, "0o"), "0O"), 8, 64)
	if err != nil || mode < 0 || mode > 0o7777 {
		return 0, fmt.Errorf("-mode %q is not an octal mode in 0..07777", text)
	}
	return mode, nil
}

// fsSource is -source: "-" is the injected reader, anything else a local file
// capped at limit bytes.
//
// THE CAP IS CHECKED ON THE READ, not only against a known size: a regular file
// is stat'd first so an oversized one fails without being read, and a pipe has
// no size to stat, so limit+1 bytes are read to learn whether it ended.
func fsSource(source string, stdin io.Reader, limit int64) ([]byte, error) {
	if source == "-" {
		if stdin == nil {
			return nil, errors.New("no stdin to read")
		}
		b, err := readLimited(stdin, limit)
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		return b, nil
	}
	f, err := os.Open(source)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source, err)
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Mode().IsRegular() && info.Size() > limit {
		return nil, fmt.Errorf("read %s: %d bytes is over the %d byte limit",
			source, info.Size(), limit)
	}
	b, err := readLimited(f, limit)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", source, err)
	}
	return b, nil
}
