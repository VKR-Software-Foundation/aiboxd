package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This file pins `aiboxd fs`: the three verbs that move files in and out of a
// sandbox on the RUNNING daemon. They speak the SDK's routes (/fs/write,
// /fs/read, /fs/mkdir) through the same fake daemon the other verb tests use
// (daemoncli_test.go).
//
// The two facts every write test checks are the route's, not this side's
// opinion: the body is gzip(tar) with Content-Type application/gzip, and the
// base directory travels in the x-cwd HEADER (handlers/fs.go:64-74). The entry
// name inside the tar is PATH relative to that base.
//
// # A relative PATH requires an absolute -cwd
//
// There is no session-working-directory fallback. The routes REFUSE a relative
// PATH with no base — /fs/write answers 400 "x-cwd header is required"
// (handlers/fs.go:70) and /fs/read and /fs/mkdir answer 400 "cwd is required
// for a relative path" (handlers/fs_read_mkdir.go:266-270) — so this side
// refuses the line as a USAGE error before sending anything: exit 2, a stderr
// line naming -cwd, and no request. A relative PATH WITH -cwd is joined to an
// absolute guest path and sent.

// --- the group page and argv -------------------------------------------------

// TestFsGroupHelpAndDispatch pins the group's shape: `fs -h` lists the three
// verbs, `fs write -h` is write's own page with write's flags, and an unknown
// verb is usage — exit 2, nothing sent.
//
// MUTATION: drop a verb from the page while keeping it dispatched (or the
// reverse) → red, because the page is rendered from fsVerbs and the dispatch is
// checked against it. Answer `fs wat` with the group page and exit 0 → red.
func TestFsGroupHelpAndDispatch(t *testing.T) {
	f, addr := newDaemonFixture(t)

	t.Run("the group page lists the verbs", func(t *testing.T) {
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "-h")
		if code != options.ExitOK {
			t.Fatalf("fs -h exited %d, want 0 (stderr %q)", code, stderr)
		}
		if stderr != "" {
			t.Errorf("fs -h wrote to stderr: %q", stderr)
		}
		if !strings.HasPrefix(stdout, "NAME\n") {
			t.Errorf("fs -h does not start with a NAME options.Section: %q", testhelp.FirstLine(stdout))
		}
		cmds := testhelp.SectionBody(t, stdout, "COMMANDS")
		for _, verb := range []string{"write", "read", "mkdir"} {
			if !strings.Contains(cmds, " "+verb+" ") {
				t.Errorf("fs -h's COMMANDS does not list %q:\n%s", verb, cmds)
			}
		}
		if strings.TrimSpace(testhelp.SectionBody(t, stdout, "EXIT STATUS")) == "" {
			t.Errorf("fs -h has an empty EXIT STATUS block:\n%s", stdout)
		}
		// The DESCRIPTION states the -cwd rule the routes enforce: a relative
		// PATH requires an absolute base. A page that still promises a
		// session-working-directory fallback teaches a usage error as normal.
		if !strings.Contains(stdout, "relative PATH requires") {
			t.Errorf("fs -h does not say a relative PATH requires an absolute -cwd:\n%s", stdout)
		}
		if !strings.Contains(stdout, "-cwd") {
			t.Errorf("fs -h's DESCRIPTION never names -cwd:\n%s", stdout)
		}
	})

	t.Run("the verb page is write's own", func(t *testing.T) {
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "-h")
		if code != options.ExitOK {
			t.Fatalf("fs write -h exited %d, want 0 (stderr %q)", code, stderr)
		}
		if got, want := testhelp.SectionBody(t, stdout, "NAME"), "aiboxd fs write"; !strings.Contains(got, want) {
			t.Errorf("fs write -h's NAME does not begin %q: %q", want, got)
		}
		for _, flag := range []string{"-source", "-cwd", "-mode"} {
			if !strings.Contains(stdout, flag) {
				t.Errorf("fs write -h does not document %s:\n%s", flag, stdout)
			}
		}
	})

	t.Run("an unknown verb is usage", func(t *testing.T) {
		before := len(f.seen())
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "wat")
		if code != options.ExitUsage {
			t.Fatalf("fs wat exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("fs wat printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "wat") {
			t.Errorf("the refusal does not name the unknown verb: %q", stderr)
		}
		if got := len(f.seen()); got != before {
			t.Errorf("fs wat sent %d request(s)", got-before)
		}
	})
}

// TestFsWriteFlagsBeforeVerb is the argv rule splitFsArgs implements: the
// group's flags may be written BEFORE the verb, and the result is the same
// request. `fs -http X write ...` and `fs write -http X ...` both reach the same
// POST.
//
// MUTATION: read the verb as the first token only → red, because -http's value
// is then taken for the verb.
func TestFsWriteFlagsBeforeVerb(t *testing.T) {
	for _, spelling := range [][]string{
		// The leading `fs` is the ROOT's word for the group; daemonverbs.FSCmd takes the
		// group's own argv.
		{"-http", "", "write", "sb-7", "/tmp/hello.txt"},
		{"write", "-http", "", "sb-7", "/tmp/hello.txt"},
	} {
		f, addr := newDaemonFixture(t)
		args := make([]string, len(spelling))
		copy(args, spelling)
		for i, a := range args {
			if a == "" && i > 0 && args[i-1] == "-http" {
				args[i] = addr
			}
		}
		// The address and token come from the environment in every other test;
		// here -http is written explicitly so both spellings exercise the flag.
		testhelp.ClearDaemonEnv(t)
		t.Cleanup(options.SetTestDefaultConfigPath(""))
		t.Setenv(options.AuthTokenEnvName(), f.token)
		t.Cleanup(options.SetTestTokenPath(filepath.Join(t.TempDir(), "token")))
		var out, errb bytes.Buffer
		code := daemonverbs.FSCmd(args, os.Stdin, &out, &errb)
		if code != options.ExitOK {
			t.Fatalf("%v exited %d, want 0 (stderr %q)", args, code, errb.String())
		}
		var posted bool
		for _, req := range f.seen() {
			if req.method == http.MethodPost && strings.HasSuffix(req.path, "/fs/write") {
				posted = true
			}
		}
		if !posted {
			t.Errorf("%v sent no fs/write request; requests: %+v", args, f.seen())
		}
	}
}

// --- fs write ----------------------------------------------------------------

// readTarGz decodes the write route's body into name → (mode, content).
func readTarGz(t *testing.T, raw string) map[string]struct {
	mode    int64
	content string
} {
	t.Helper()
	gz, err := gzip.NewReader(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("the write body is not gzip: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := map[string]struct {
		mode    int64
		content string
	}{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("the write body is not a readable tar: %v", err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read the tar entry %q: %v", hdr.Name, err)
		}
		out[hdr.Name] = struct {
			mode    int64
			content string
		}{hdr.Mode, string(b)}
	}
	return out
}

// TestFsWriteUploadsTarGzWithCwdHeader is the write route's wire shape in full:
// application/gzip, the base in x-cwd, and one tar entry carrying the name, the
// mode and the exact bytes.
//
// MUTATION: send the bytes as a plain body → red on the gzip decode. Put the
// base in the JSON body instead of the header → red on x-cwd. Drop the mode →
// red, because the entry would land 0000.
func TestFsWriteUploadsTarGzWithCwdHeader(t *testing.T) {
	f, addr := newDaemonFixture(t)
	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("hello from the host\n"), 0o600); err != nil {
		t.Fatalf("write the source: %v", err)
	}

	code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "/tmp/hello.txt",
		"-source", src, "-cwd", "/tmp")
	if code != options.ExitOK {
		t.Fatalf("fs write exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("fs write printed %q on stdout; the upload's stdout is empty", stdout)
	}
	if !strings.Contains(stderr, "hello.txt") {
		t.Errorf("fs write said nothing about the file on stderr: %q", stderr)
	}

	post := f.last(t)
	if !strings.HasSuffix(post.path, "/fs/write") {
		t.Fatalf("fs write posted to %s, want .../fs/write", post.path)
	}
	if got, want := post.contentType, "application/gzip"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
	if got, want := post.xcwd, "/tmp"; got != want {
		t.Errorf("x-cwd = %q, want %q: the base travels in the header, not the body", got, want)
	}
	entries := readTarGz(t, post.body)
	if len(entries) != 1 {
		t.Fatalf("the archive carries %d entries, want 1: %v", len(entries), entries)
	}
	entry, ok := entries["hello.txt"]
	if !ok {
		t.Fatalf("the archive has no entry %q: %v", "hello.txt", entries)
	}
	if entry.mode != 0o644 {
		t.Errorf("the entry's mode = %04o, want 0644 (the -mode default)", entry.mode)
	}
	if got, want := entry.content, "hello from the host\n"; got != want {
		t.Errorf("the entry's content = %q, want %q", got, want)
	}
}

// TestFsWriteRelativePath is the -cwd rule for a relative PATH: an absolute
// -cwd is REQUIRED, because the write route refuses a relative PATH with no base
// (handlers/fs.go:70, 400 "x-cwd header is required") and there is no
// session-working-directory fallback. With -cwd the base travels in the header
// and the entry is the path itself. An escaping PATH is refused as usage either
// way, and so is a relative -cwd.
//
// MUTATION: pass a relative PATH through with an empty base instead of refusing
// it → red on the exit-2 assertion, because the line would then be a 400 from
// the daemon rather than this side's usage error. Send an escaping PATH and let
// the daemon join it → red, because a traversal then reaches a directory the
// operator did not name.
func TestFsWriteRelativePath(t *testing.T) {
	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatalf("write the source: %v", err)
	}

	t.Run("relative PATH requires an absolute -cwd", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "hello.txt",
			"-source", src)
		if code != options.ExitUsage {
			t.Fatalf("a relative PATH with no -cwd exited %d, want %d (usage): %q",
				code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "-cwd") {
			t.Errorf("the refusal does not name -cwd: %q", stderr)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/write") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})

	t.Run("a relative -cwd is usage", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "hello.txt",
			"-source", src, "-cwd", "tmp")
		if code != options.ExitUsage {
			t.Fatalf("a relative -cwd exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "-cwd") {
			t.Errorf("the refusal does not name -cwd: %q", stderr)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/write") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})

	t.Run("an escaping path is usage", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "../hello.txt",
			"-source", src, "-cwd", "/tmp")
		if code != options.ExitUsage {
			t.Fatalf("an escaping path exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "-cwd") {
			t.Errorf("the refusal does not name -cwd: %q", stderr)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/write") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})

	t.Run("with -cwd the entry is the path", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, _, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "hello.txt",
			"-source", src, "-cwd", "/tmp")
		if code != options.ExitOK {
			t.Fatalf("fs write exited %d, want 0 (stderr %q)", code, stderr)
		}
		post := f.last(t)
		if post.xcwd != "/tmp" {
			t.Errorf("x-cwd = %q, want /tmp", post.xcwd)
		}
		entries := readTarGz(t, post.body)
		if _, ok := entries["hello.txt"]; !ok {
			t.Errorf("the archive has no entry hello.txt: %v", entries)
		}
	})
}

// TestFsWriteAbsolutePathInsideCwd is the other -cwd rule: an absolute PATH must
// be INSIDE the base, and the archive entry is PATH relative to it. Outside the
// base — or the base itself — is usage.
//
// # The root base is the edge
//
// fsRelativeTo has a special case for base "/", because the separator-terminated
// prefix of "/" is "//" and would match nothing. The special case must not accept
// the base ITSELF: `fs write NAME / -cwd /` would derive the empty entry "" and
// the route would then join it back onto the base, writing over the directory it
// names rather than a file under it. So PATH == cwd is refused for EVERY base,
// "/" included, while a real file inside "/" is still accepted.
//
// MUTATION: accept a PATH outside -cwd and send its basename → red, because the
// file then lands in a directory the operator did not name. Drop the
// rel == "." guard only for base "/" → red on the root-base assertion, because
// the empty entry is then sent and the CLI prints success for a write that
// overwrote a directory.
func TestFsWriteAbsolutePathInsideCwd(t *testing.T) {
	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatalf("write the source: %v", err)
	}

	t.Run("inside the base", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, _, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "/tmp/sub/hello.txt",
			"-source", src, "-cwd", "/tmp")
		if code != options.ExitOK {
			t.Fatalf("fs write exited %d, want 0 (stderr %q)", code, stderr)
		}
		post := f.last(t)
		if post.xcwd != "/tmp" {
			t.Errorf("x-cwd = %q, want /tmp", post.xcwd)
		}
		entries := readTarGz(t, post.body)
		if _, ok := entries["sub/hello.txt"]; !ok {
			t.Errorf("the archive entry is not sub/hello.txt: %v", entries)
		}
	})

	t.Run("outside the base is usage", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "/etc/passwd",
			"-source", src, "-cwd", "/tmp")
		if code != options.ExitUsage {
			t.Fatalf("a PATH outside -cwd exited %d, want %d (usage): %q",
				code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/write") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})

	t.Run("the base itself is usage, root included", func(t *testing.T) {
		for _, cwd := range []string{"/", "/tmp"} {
			f, addr := newDaemonFixture(t)
			code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", cwd,
				"-source", src, "-cwd", cwd)
			if code != options.ExitUsage {
				t.Errorf("a PATH equal to -cwd %q exited %d, want %d (usage): %q",
					cwd, code, options.ExitUsage, stderr)
				continue
			}
			if stdout != "" {
				t.Errorf("a usage error printed %q on stdout", stdout)
			}
			// The refusal names the command line's mistake: -cwd, the path, or
			// both depending on which side the shipped message starts from.
			if !strings.Contains(stderr, "-cwd") && !strings.Contains(stderr, cwd) {
				t.Errorf("the refusal names neither -cwd nor %q: %q", cwd, stderr)
			}
			for _, req := range f.seen() {
				if strings.HasSuffix(req.path, "/fs/write") {
					t.Errorf("a usage error sent %s", req.path)
				}
			}
			// And no false success line: a write that sent nothing must not say
			// it wrote.
			if strings.Contains(stderr, "wrote ") {
				t.Errorf("a refused write printed a success line: %q", stderr)
			}
		}
	})

	t.Run("a file under the root base is written", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, _, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "/tmp/hello.txt",
			"-source", src, "-cwd", "/")
		if code != options.ExitOK {
			t.Fatalf("a file inside -cwd / exited %d, want 0 (stderr %q)", code, stderr)
		}
		post := f.last(t)
		if post.xcwd != "/" {
			t.Errorf("x-cwd = %q, want /", post.xcwd)
		}
		entries := readTarGz(t, post.body)
		if _, ok := entries["tmp/hello.txt"]; !ok {
			t.Errorf("the archive entry is not tmp/hello.txt: %v", entries)
		}
	})
}

// TestFsWriteStdinSourceAndMode is `-source -` with an injected stdin and a
// non-default -mode: the bytes are this process's stdin and the tar entry
// carries the mode asked for. An unparseable -mode is usage, before any read.
//
// # -mode is octal, and its prefix is case-blind
//
// The value is READ IN BASE 8, so a leading "+" is not a sign this flag accepts:
// `-mode +755` is 509 decimal and must be refused rather than read as 0755 in
// disguise. The optional `0o` prefix is likewise the Go literal's, so the
// uppercase `0O` spelling is the same request — refusing it would tell an
// operator their line is malformed when the value is exactly what they meant.
//
// MUTATION: ignore -mode → red on the 0755 assertions. Accept "+755" → red on
// the plus-prefix assertion, because a mode nobody stated would be applied.
// Accept only lowercase "0o" → red on the uppercase assertion, because `0O755`
// is the same mode written as a Go literal.
func TestFsWriteStdinSourceAndMode(t *testing.T) {
	payload := []byte("#!/bin/sh\necho hi\n")

	// writeMode runs one stdin-sourced write and returns the tar entry's mode,
	// failing the test when the line does not succeed.
	writeMode := func(t *testing.T, mode string) int64 {
		t.Helper()
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLIWithStdin(t, f, addr, bytes.NewReader(payload),
			"fs", "write", "sb-7", "/tmp/run.sh", "-source", "-", "-mode", mode)
		if code != options.ExitOK {
			t.Fatalf("-mode %q exited %d, want 0 (stderr %q)", mode, code, stderr)
		}
		if stdout != "" {
			t.Errorf("-mode %q printed %q on stdout", mode, stdout)
		}
		post := f.last(t)
		if got, want := post.xcwd, "/tmp"; got != want {
			t.Errorf("-mode %q sent x-cwd %q, want %q", mode, got, want)
		}
		entries := readTarGz(t, post.body)
		entry, ok := entries["run.sh"]
		if !ok {
			t.Fatalf("-mode %q sent no entry run.sh: %v", mode, entries)
		}
		if entry.content != string(payload) {
			t.Errorf("-mode %q sent content %q, want %q", mode, entry.content, payload)
		}
		return entry.mode
	}

	t.Run("stdin source and mode", func(t *testing.T) {
		if got := writeMode(t, "0755"); got != 0o755 {
			t.Errorf("the entry's mode = %04o, want 0755", got)
		}
	})

	t.Run("an uppercase octal prefix is the same mode", func(t *testing.T) {
		if got := writeMode(t, "0O755"); got != 0o755 {
			t.Errorf("the entry's mode = %04o, want 0755: 0O755 is 0o755", got)
		}
	})

	t.Run("an invalid mode is usage", func(t *testing.T) {
		for _, mode := range []string{"surprise", "+755"} {
			f, addr := newDaemonFixture(t)
			code, stdout, stderr := daemonCLIWithStdin(t, f, addr, bytes.NewReader(payload),
				"fs", "write", "sb-7", "/tmp/run.sh", "-source", "-", "-mode", mode)
			if code != options.ExitUsage {
				t.Errorf("-mode %q exited %d, want %d (usage): %q", mode, code, options.ExitUsage, stderr)
				continue
			}
			if stdout != "" {
				t.Errorf("-mode %q printed %q on stdout", mode, stdout)
			}
			if !strings.Contains(stderr, "-mode") {
				t.Errorf("-mode %q's refusal does not name -mode: %q", mode, stderr)
			}
			for _, req := range f.seen() {
				if strings.HasSuffix(req.path, "/fs/write") {
					t.Errorf("-mode %q sent %s; the line is refused before a request", mode, req.path)
				}
			}
		}
	})
}

// TestFsWriteDaemonErrorPropagates is the refusal path: a 400 from the route is
// exit 1, the daemon's CODE reaches stderr, and stdout stays empty.
//
// MUTATION: return 0 → red. Print the envelope on stdout → red.
func TestFsWriteDaemonErrorPropagates(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.fsWriteError.status = http.StatusBadRequest
	f.fsWriteError.code = "path_escapes_base"
	f.fsWriteError.msg = "entry escapes the base"
	src := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatalf("write the source: %v", err)
	}

	code, stdout, stderr := daemonCLI(t, f, addr, "fs", "write", "sb-7", "/tmp/hello.txt",
		"-source", src)
	if code != options.ExitFail {
		t.Fatalf("fs write of a refused archive exited %d, want %d (stderr %q)",
			code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed fs write printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "path_escapes_base") {
		t.Errorf("the refusal does not carry the daemon's code: %q", stderr)
	}
}

// --- fs read -----------------------------------------------------------------

// TestFsReadWritesRawBytes is read's contract: the route's bytes reach this
// process's stdout EXACTLY — no added newline, so `> local` reproduces the
// guest's file — and the request is {path,cwd}. A relative PATH requires an
// absolute -cwd and is joined to it; with no -cwd it is usage and nothing is
// sent, and an escaping one is usage too.
//
// MUTATION: print the path plus the bytes → red on the exact match. Pass a
// relative PATH through with no base → red on the exit-2 assertion, because the
// route answers 400 "cwd is required for a relative path"
// (handlers/fs_read_mkdir.go:266-270) and that is the daemon's refusal, not a
// usage error.
func TestFsReadWritesRawBytes(t *testing.T) {
	t.Run("absolute path", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "read", "sb-7", "/vercel/sandbox/a.txt")
		if code != options.ExitOK {
			t.Fatalf("fs read exited %d, want 0 (stderr %q)", code, stderr)
		}
		if stdout != f.fsReadBody {
			t.Errorf("stdout = %q, want the route's bytes verbatim %q", stdout, f.fsReadBody)
		}
		post := f.last(t)
		if !strings.HasSuffix(post.path, "/fs/read") {
			t.Fatalf("fs read posted to %s", post.path)
		}
		if post.accept != "application/octet-stream" {
			t.Errorf("Accept = %q, want application/octet-stream", post.accept)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(post.body), &body); err != nil {
			t.Fatalf("the read body is not JSON: %q", post.body)
		}
		if body["path"] != "/vercel/sandbox/a.txt" {
			t.Errorf("path = %v, want /vercel/sandbox/a.txt", body["path"])
		}
	})

	t.Run("relative with -cwd", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, _, stderr := daemonCLI(t, f, addr, "fs", "read", "sb-7", "a.txt", "-cwd", "/tmp")
		if code != options.ExitOK {
			t.Fatalf("fs read exited %d, want 0 (stderr %q)", code, stderr)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(f.last(t).body), &body); err != nil {
			t.Fatalf("the read body is not JSON: %q", f.last(t).body)
		}
		if body["path"] != "/tmp/a.txt" {
			t.Errorf("path = %v, want the joined /tmp/a.txt", body["path"])
		}
		if body["cwd"] != "/tmp" {
			t.Errorf("cwd = %v, want /tmp", body["cwd"])
		}
	})

	t.Run("relative PATH requires an absolute -cwd", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "read", "sb-7", "a.txt")
		if code != options.ExitUsage {
			t.Fatalf("a relative PATH with no -cwd exited %d, want %d (usage): %q",
				code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "-cwd") {
			t.Errorf("the refusal does not name -cwd: %q", stderr)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/read") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})

	t.Run("an escaping path is usage", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "read", "sb-7", "../a.txt")
		if code != options.ExitUsage {
			t.Fatalf("an escaping path exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/read") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})
}

// TestFsReadNotFoundFailsWithoutStdout is the 404: exit 1, the daemon's
// file_not_found on stderr, and NOTHING on stdout — a redirect must not leave a
// truncated file that looks like the guest's.
//
// MUTATION: copy the error envelope to stdout → red on the empty-stdout
// assertion.
func TestFsReadNotFoundFailsWithoutStdout(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "fs", "read", "sb-7", f.missingPath)
	if code != options.ExitFail {
		t.Fatalf("fs read of a missing file exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed fs read printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "file_not_found") {
		t.Errorf("the refusal does not carry the daemon's code: %q", stderr)
	}
}

// --- fs mkdir ----------------------------------------------------------------

// TestFsMkdirCreatesDirectory is the third verb: stdout is empty (there is no
// content), stderr confirms, and the request is {path,cwd} like read's. It also
// pins mkdir's -cwd rule, which is read's: a relative PATH requires an absolute
// -cwd and is joined to it, and with no -cwd the line is usage with nothing
// sent.
//
// MUTATION: print the path on stdout → red. Send the relative PATH unjoined → red
// on the absolute-path assertion. Pass a relative PATH through with no base → red
// on the exit-2 assertion.
func TestFsMkdirCreatesDirectory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		path     string
		cwd      string
		wantBody string
	}{
		{"absolute", "/vercel/sandbox/logs", "", "/vercel/sandbox/logs"},
		{"relative with -cwd", "logs", "/tmp", "/tmp/logs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			args := []string{"fs", "mkdir", "sb-7", tc.path}
			if tc.cwd != "" {
				args = append(args, "-cwd", tc.cwd)
			}
			code, stdout, stderr := daemonCLI(t, f, addr, args...)
			if code != options.ExitOK {
				t.Fatalf("fs mkdir exited %d, want 0 (stderr %q)", code, stderr)
			}
			if stdout != "" {
				t.Errorf("fs mkdir printed %q on stdout; there is no content to print", stdout)
			}
			if !strings.Contains(stderr, "created") {
				t.Errorf("fs mkdir said nothing on stderr: %q", stderr)
			}
			post := f.last(t)
			if !strings.HasSuffix(post.path, "/fs/mkdir") {
				t.Fatalf("fs mkdir posted to %s", post.path)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(post.body), &body); err != nil {
				t.Fatalf("the mkdir body is not JSON: %q", post.body)
			}
			if body["path"] != tc.wantBody {
				t.Errorf("path = %v, want %q", body["path"], tc.wantBody)
			}
		})
	}

	t.Run("relative PATH requires an absolute -cwd", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "fs", "mkdir", "sb-7", "logs")
		if code != options.ExitUsage {
			t.Fatalf("a relative PATH with no -cwd exited %d, want %d (usage): %q",
				code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("a usage error printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "-cwd") {
			t.Errorf("the refusal does not name -cwd: %q", stderr)
		}
		for _, req := range f.seen() {
			if strings.HasSuffix(req.path, "/fs/mkdir") {
				t.Errorf("a usage error sent %s", req.path)
			}
		}
	})
}
