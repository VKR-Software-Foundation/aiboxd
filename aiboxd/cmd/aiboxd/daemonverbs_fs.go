package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"aiboxd/internal/cliui"
	"aiboxd/internal/daemonclient"
)

// This file is `aiboxd fs`: a command GROUP of the three filesystem verbs a
// RUNNING daemon answers, `write`, `read` and `mkdir`.
//
// It is a client of the daemon for the same reason the five top-level verbs are
// (daemonverbs.go:17-38): the files live in a guest the daemon owns, so a
// process-local adapter could not see them. The routes are the SDK's
// (`/fs/write`, `/fs/read`, `/fs/mkdir`) and require a session id, which is why
// every verb resolves NAME to its CURRENT session first.
//
// # Guest paths have slash semantics
//
// PATH is a GUEST path, so it is cleaned with path.Clean and never with
// filepath: the client runs on a Linux host today, but a command whose meaning
// changes with the host's separator is one that writes a different file than the
// one named. A guest path is either absolute (a leading slash) or relative to
// -cwd; there is no other base, because neither route on this wire accepts one.
//
// # The -cwd rules, stated once
//
//	-cwd supplied  it must be ABSOLUTE. A relative base is resolved by the
//	               daemon against a working directory the client cannot see, so
//	               accepting one would make the request's meaning depend on
//	               state this side does not hold.
//	PATH absolute  needs no -cwd. With -cwd, PATH must be INSIDE it: the write
//	               route needs a base and an archive entry relative to that
//	               base, and a PATH outside it is not expressible as one entry.
//	PATH relative  REQUIRES an absolute -cwd, and must not escape it. The routes
//	               refuse a relative path with an empty base (handlers_fs.go:92-97
//	               "x-cwd header is required", handlers_fs_read_mkdir.go:285-289
//	               "cwd is required for a relative path"), and there is no
//	               session-cwd fallback to rely on.
//
// Every refusal is made HERE, as a usage error, rather than sent to the daemon to
// be refused there: a path that leaves the base, or one the route cannot even
// address, is the command line's mistake, and a 400 from the daemon would name a
// route rather than the argument.

// fsVerb is one entry in the group's command table.
type fsVerb struct {
	// summary is the one-line description in the group page's COMMANDS block.
	summary string
	// operand is the SYNOPSIS operand the verb's own page names.
	operand string
}

// fsVerbs is the group's dispatch table. It is DATA for the reason sandboxVerbs
// is: the group page is rendered FROM it, so a verb listed but not dispatched,
// and one dispatched but not listed, is a disagreement with one source.
var fsVerbs = map[string]fsVerb{
	"write": {
		summary: "upload a local file into the sandbox",
		operand: "NAME PATH",
	},
	"read": {
		summary: "copy a sandbox file to stdout",
		operand: "NAME PATH",
	},
	"mkdir": {
		summary: "create a directory, and missing parents",
		operand: "NAME PATH",
	},
}

// fsVerbOrder is the group page's listing order: upload, then read back, then
// the one verb that creates something with no content.
var fsVerbOrder = []string{"write", "read", "mkdir"}

// fsVerbNames is the table's keys in listing order, with anything added to the
// map but not to fsVerbOrder listed after it rather than dropped.
func fsVerbNames() []string {
	names := make([]string, 0, len(fsVerbs))
	for _, name := range fsVerbOrder {
		if _, ok := fsVerbs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range fsVerbs {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// fsWriteLimit is the largest source `fs write` will send in one upload.
//
// It is a CLIENT limit matching the routes' own: the daemon reads the whole
// archive before writing anything (handlers_fs.go:103) and caps one entry at 64
// MiB. Refusing on this side means a 100 MiB file fails as "the file is too big"
// before it is read into memory, rather than after.
const fsWriteLimit = 64 << 20

// fsCommonFlagNames is what `fs write`, `fs read` and `fs mkdir` each bind
// beyond the daemon's own flags, so the PATH splitter recognises their values.
func fsCommonFlagNames() []string {
	return []string{"source", "cwd", "mode", jsonFlag}
}

// fsSplitFlagSet is the flag set splitFsArgs walks: the daemon's registration
// plus every fs verb's own flags, so a flag written on either side of the verb
// is known to be a flag — and whether it takes a value.
//
// The fs verbs bind -source/-cwd/-mode through registerDaemonVerbs, which SKIPS
// the daemon's names for them (daemonVerbShadow). The group page's set is
// therefore one verb's set at a time; the splitter needs the UNION, because it
// runs before it knows which verb it is looking at.
func fsSplitFlagSet() *flag.FlagSet {
	fs := newFlagSet()
	registerFlagsExcept(fs, fsCommonFlagNames())
	fs.String("source", "-", "local file to upload, or - for stdin")
	fs.String("cwd", "", "absolute base directory inside the sandbox")
	fs.String("mode", "0644", "file mode in octal, for example 0755")
	fs.Bool(jsonFlag, false, "print the daemon's JSON response")
	return fs
}

// fsGroupPageFlagSet is the group page's GLOBAL OPTIONS: the daemon's
// registration, without the fs verbs' own flags.
//
// The page documents what the GROUP accepts before its verb. -source and -mode
// mean nothing to `fs read`, so they belong on `fs write`'s page and not here;
// -cwd does apply to all three, but it is still the verb's setting and is
// documented there, once per verb, so a reader of `fs mkdir -h` sees it.
func fsGroupPageFlagSet() *flag.FlagSet {
	fs := newFlagSet()
	registerFlagsExcept(fs, fsCommonFlagNames())
	return fs
}

// splitFsArgs finds the VERB: the first token that is neither a flag nor a
// flag's value, the rule splitSandboxArgs states (sandbox.go:469-471) and this
// copies because the two walk different flag sets — a group page here, a group
// page plus every verb's own there.
func splitFsArgs(args []string) (verb string, before, after []string) {
	fs := fsSplitFlagSet()
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return args[i+1], before, args[i+2:]
			}
			return "", before, nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return a, before, args[i+1:]
		}
		before = append(before, a)
		name, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || isBoolFlag(fs, name) {
			continue
		}
		// A non-boolean flag written without "=" takes the next token, which is
		// why `fs -cwd /tmp write` must not read /tmp as the verb.
		if i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	return "", args, nil
}

// fsCmd is `aiboxd fs`: dispatch one verb, or print a page.
func fsCmd(args []string, stdout, stderr io.Writer) int {
	return fsCmdWithStdin(args, os.Stdin, stdout, stderr)
}

// fsCmdWithStdin is fsCmd with the reader `fs write -source -` consumes.
//
// The group has TWO dispatch sites, like `sandbox`: a bare `fs` or `fs help` is a
// request for a page, and a verb is a request for work. The page path parses the
// flags beside it first (sandboxHelpPage's policy), so `fs -h -backend=nope` is
// refused for the reason a verb would be rather than answered with a page.
func fsCmdWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verb, before, after := splitFsArgs(args)

	if verb == "" || verb == "help" {
		return fsHelpPage(verb, before, after, stdout, stderr)
	}
	if _, ok := fsVerbs[verb]; !ok {
		fmt.Fprintf(stderr, "aiboxd: no such fs verb %q\n\n", verb)
		fmt.Fprint(stderr, fsGroupUsage())
		return exitUsage
	}

	// The verb's own parser sees the flags written BEFORE the verb followed by
	// the rest: `fs -cwd /tmp write NAME PATH` and `fs write -cwd /tmp NAME PATH`
	// are the same invocation, and only one of them has the flag after the body
	// of the line. The name is appended so the error messages quote the group.
	argv := append(slices.Clone(before), after...)
	switch verb {
	case "write":
		return fsWriteBody(argv, stdin, stdout, stderr)
	case "read":
		return fsReadBody(argv, stdout, stderr)
	case "mkdir":
		return fsMkdirBody(argv, stdout, stderr)
	}
	// Unreachable: the lookup above lists the verbs, and this switch covers each.
	return exitUsage
}

// fsHelpPage answers a request for a page: the group's page for "" or "help",
// and VERB's page for `help VERB` or `-h VERB`.
//
// A page is answered only after the flags beside it parse, which is the group's
// policy (sandbox.go:416-421): a page printed for an argv that does not parse
// teaches that a typo is harmless.
func fsHelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flags := after
	if verb == "help" {
		if len(flags) > 0 && !strings.HasPrefix(flags[0], "-") {
			wantVerb = flags[0]
			flags = flags[1:]
		}
	}

	args := append(slices.Clone(before), flags...)
	rootArgs, groupArgs := splitRootConfig(args)
	if _, _, _, err := resolveConfigWith(rootArgs, groupArgs, nil, nil,
		func(fs *flag.FlagSet) *sandboxVerbFlags {
			vf := &sandboxVerbFlags{}
			fs.BoolVar(&vf.help, "h", false, "print this page")
			fs.BoolVar(&vf.help, "help", false, "print this page")
			return vf
		}); err != nil {
		return exitFor(stderr, err)
	}

	if wantVerb != "" {
		if _, ok := fsVerbs[wantVerb]; !ok {
			return exitFor(stderr, usageErr(fmt.Errorf("no such fs verb %q", wantVerb)))
		}
		fmt.Fprint(stdout, daemonVerbUsage("fs "+wantVerb))
		return exitOK
	}
	fmt.Fprint(stdout, fsGroupUsage())
	return exitOK
}

// fsGroupUsage is `aiboxd fs help`: the group's own page.
func fsGroupUsage() string {
	labels := make([]string, 0, len(fsVerbs))
	descs := make([]string, 0, len(fsVerbs))
	for _, name := range fsVerbNames() {
		labels = append(labels, name)
		descs = append(descs, fsVerbs[name].summary)
	}
	sections := []section{
		{Header: "NAME", Lines: []string{
			"  aiboxd fs - copy files in and out of a sandbox's current session",
		}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd fs [GLOBAL OPTIONS] VERB [ARGS]",
		}},
		{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Upload, download and create files in the session of a sandbox on the running " +
				"daemon. PATH is a guest path with Unix semantics: absolute, or relative to " +
				"-cwd, where a relative PATH requires an absolute -cwd. -cwd is always " +
				"absolute, and a PATH outside it is refused here rather than by the daemon.")},
		{Header: "COMMANDS", Lines: cliui.Columns(labels, descs)},
		cliui.OptionsSection("GLOBAL OPTIONS", cliui.OptionEntries(fsGroupPageFlagSet(), nil)),
		{Header: "EXIT STATUS", Lines: cliui.ExitStatusLines()},
		{Header: "EXAMPLES", Lines: []string{
			"  aiboxd fs write sb-1 app/hello.txt -cwd /vercel/sandbox -source hello.txt",
			"  aiboxd fs read sb-1 app/hello.txt -cwd /vercel/sandbox",
			"  aiboxd fs mkdir sb-1 /vercel/sandbox/logs",
		}},
		{Header: "SEE ALSO", Lines: []string{
			"  aiboxd(8), aiboxd-fs-write(8), aiboxd-fs-read(8), aiboxd-fs-mkdir(8)",
		}},
	}
	return manualPage(sections...)
}

// --- write --------------------------------------------------------------------

// fsWriteBody is `aiboxd fs write NAME PATH`: upload one local file into the
// sandbox.
//
// THE SOURCE IS READ BEFORE THE SESSION IS RESOLVED, so a missing local file is
// reported without a round trip, and a file over fsWriteLimit is refused before
// a byte of it is buffered. Only the ORDER of the two failures changes, not
// either message.
func fsWriteBody(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("fs write", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("fs write"))
		return exitOK
	}
	if len(inv.args) != 2 {
		return exitFor(stderr, usageErr(errors.New("aiboxd fs write NAME PATH")))
	}
	name, guestPath := inv.args[0], inv.args[1]

	mode, err := parseFsMode(inv.flags.mode)
	if err != nil {
		return exitFor(stderr, usageErr(err))
	}
	base, entry, err := fsWriteTarget(guestPath, inv.flags.cwd)
	if err != nil {
		return exitFor(stderr, usageErr(err))
	}

	content, err := fsSource(inv.flags.source, stdin, fsWriteLimit)
	if err != nil {
		return daemonFail(stderr, err)
	}

	sessionID, err := currentSession(context.Background(), inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	files := []daemonclient.File{{Name: entry, Mode: mode, Content: content}}
	if err := inv.client.WriteFiles(context.Background(), sessionID, base, files); err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	// STDOUT IS EMPTY: the operator already knows which path they wrote. The line
	// on stderr is confirmation, including how many bytes landed.
	fmt.Fprintf(stderr, "wrote %s to %s (%d bytes)\n", guestPath, name, len(content))
	return exitOK
}

// fsWriteTarget is the (base, tar entry) pair for PATH under -cwd, applying the
// -cwd rules the file header states. It returns the pair the write route needs,
// or a usage error naming what the route cannot address.
//
// A RELATIVE PATH WITH NO -cwd IS REFUSED rather than passed through: the write
// route rejects an empty x-cwd header (handlers_fs.go:92-97), so sending it would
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
		// SKIPS the entry (handlers_fs.go:472-475) while answering success, so the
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

// readLimited reads r to EOF, failing when it holds more than limit bytes.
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
		return exitOK
	}
	if len(inv.args) != 2 {
		return exitFor(stderr, usageErr(errors.New("aiboxd fs read NAME PATH")))
	}
	name, guestPath := inv.args[0], inv.args[1]

	cleanPath, cleanCwd, err := fsTarget(guestPath, inv.flags.cwd)
	if err != nil {
		return exitFor(stderr, usageErr(err))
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
	return exitOK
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
		return exitOK
	}
	if len(inv.args) != 2 {
		return exitFor(stderr, usageErr(errors.New("aiboxd fs mkdir NAME PATH")))
	}
	name, guestPath := inv.args[0], inv.args[1]

	cleanPath, cleanCwd, err := fsTarget(guestPath, inv.flags.cwd)
	if err != nil {
		return exitFor(stderr, usageErr(err))
	}

	sessionID, err := currentSession(context.Background(), inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if err := inv.client.Mkdir(context.Background(), sessionID, cleanPath, cleanCwd); err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	fmt.Fprintf(stderr, "created %s in %s\n", guestPath, name)
	return exitOK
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
