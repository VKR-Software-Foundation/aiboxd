package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"

	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path"
	"sort"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
)

// fs/write delivers bytes by EXEC INSIDE THE CONTAINER.
//
// THE DEFECT THESE TESTS EXIST FOR: fs/write used to go through
// command.FileWriter.WriteFiles -> kata CopyFile to
// /run/kata-containers/shared/containers/<path> (internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go:19). That is
// a GUEST path. The container's filesystem is a different path object — its
// mount table is exactly /proc /sys /dev /dev/pts /dev/shm /dev/mqueue
// (internal/adapters/outbound/runtime/kata/payload/payload_spec.go:94-101) and CreateContainerRequest.SharedMounts is never
// assigned anywhere in the repo — so the copy SUCCEEDED, answered 200, and left
// the bytes somewhere no container can see. Measured live: fs.mkdir +
// fs.writeFile both reported ok, fs.readFile then 404'd, and `find / -name
// a.txt` inside the container found nothing.
//
// fs/mkdir and fs/read were never broken because they exec inside the
// container (handlers_fs_read_mkdir.go). fs/write now does the same, and these
// tests assert the mechanism at the only layer that can see it: the exact guest
// argv, on the same s.fs channel those two routes use.

// TestFsWriteIntoTheContainerIsWhatFeedsFsReadBack is the NORTH STAR.
//
// No unit test of either route can catch a namespace split, because each route
// was individually correct while writing and reading two DIFFERENT trees. What
// this asserts is the seam: the file fs/write creates is the one fs/read finds
// at the same path — one session, one server, one channel, both routes.
//
// The guest is modeled inside the container's namespace (containerGuest), and
// it answers `cat` from the tree fs/write built, so `cat <path>` returns the
// bytes fs/write delivered. Under the copy-to-the-guest-shared-dir mechanism
// this test cannot be satisfied by construction: the write never touches the
// container tree, so the subsequent read finds nothing and answers 404.
//
// What it does NOT prove is that a real guest's /run and the container's /run
// are different path objects — that is a kernel fact (internal/adapters/outbound/runtime/kata/payload/payload_spec.go:94-101), not
// something a stub can model. Only a boot settles the real round trip.
func TestFsWriteIntoTheContainerIsWhatFeedsFsReadBack(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-read").Session.ID

	const guestPath = "/vercel/sandbox/notes/README.md"
	content := []byte("package main\n")

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "notes", typ: tar.TypeDir, mode: 0o755},
		{name: "notes/README.md", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("fs/write: status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	read := h.fsRead(t, sess, guestPath, "")
	if read.Code != http.StatusOK {
		t.Fatalf("fs/read of the path fs/write just reported success for: status = %d, want 200. "+
			"A 404 here is the namespace split: the bytes went somewhere the container cannot see "+
			"(the guest shared dir), not to %q. Guest tree: %v; body = %s",
			read.Code, guestPath, guest.files(), read.Body.String())
	}
	if got := read.Body.Bytes(); !bytes.Equal(got, content) {
		t.Fatalf("fs/read body = %q, want the bytes fs/write carried (%q)", got, content)
	}
}

// TestFsWriteRoundTripsBinaryBytesThroughTheGuest pins that the delivery
// mechanism is byte-exact, not text.
//
// The fixture is deliberately not UTF-8 and not shell-safe: 0x00 0xff 0xfe plus
// a quote, a backslash, a newline and a NUL. A mechanism that splices the
// content into a shell command, or that decodes it as text anywhere, corrupts
// or truncates this. fs/read earned the same assertion with `cat --` and an
// ARGV path (handlers_fs_read_mkdir.go:116-130); fs/write must earn it the same
// way.
func TestFsWriteRoundTripsBinaryBytesThroughTheGuest(t *testing.T) {
	raw := []byte{0x00, 0xff, 0xfe, 'h', 'i', '\n', 0x00, '\'', '\\', '"', 0x1b, 0x7f}

	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-binary").Session.ID

	const guestPath = "/vercel/sandbox/blob.bin"
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "blob.bin", typ: tar.TypeReg, mode: 0o644, data: raw},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("fs/write: status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	read := h.fsRead(t, sess, guestPath, "")
	if read.Code != http.StatusOK {
		t.Fatalf("fs/read: status = %d, want 200; body = %s", read.Code, read.Body.String())
	}
	if got := read.Body.Bytes(); !bytes.Equal(got, raw) {
		t.Fatalf("round trip lost bytes: body = % x, want % x", got, raw)
	}
}

// TestFsWriteCreatesParentDirectories pins the behaviour the CopyFile path had
// for free: the SDK's writeFile does not require the parent to exist
// (api-client.js:386-409 only normalise the entry name), and the old mechanism
// created parents with mkdir_all inside the agent (rpc.rs:2356-2373).
//
// The archive carries NO directory entry, so a delivery that relies on tar
// ordering fails here.
func TestFsWriteCreatesParentDirectories(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-parents").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "a/b/c/deep.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("deep\n")},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("fs/write: status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if !guest.has("/vercel/sandbox/a/b/c/deep.txt") {
		t.Fatalf("/vercel/sandbox/a/b/c/deep.txt is not in the container's tree after fs/write; "+
			"the directories were not created. Guest tree: %v", guest.files())
	}
}

// TestFsWriteIssuesOneCommandPerFileInsideTheContainer pins that a path is
// ADDRESSED AS DATA, not as shell syntax.
//
// The old mechanism could not satisfy this at all: it addressed a guest path
// that no container sees. Under any exec mechanism the path does appear in the
// command text, so the property is not "the path is a separate argv word" but
// "every occurrence of the path is inside a single-quoted word, and the quoted
// word re-reads as exactly the path". A name containing `'`, `;`, a space or a
// newline therefore cannot end the quoting and start a command.
//
// HOW MANY COMMANDS: a file's delivery is up to three execs (open, one append
// per chunk, install), so this asks that the file's commands are the delivery
// statements — all `sh`, all addressed to this one entry — rather than pinning a
// count. The count is pinned by TestFsWritePayloadChunksCoverOneEntry.
func TestFsWriteIssuesOneCommandPerFileInsideTheContainer(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-argv").Session.ID

	const odd = "/vercel/sandbox/odd name'; rm -rf /.txt"
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "odd name'; rm -rf /.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("fs/write: status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	if len(guest.calls) == 0 {
		t.Fatal("the guest saw no commands; the entry was not delivered")
	}
	quoted := guestfs.ShellQuote(odd)
	sawTarget := false
	for _, call := range guest.calls {
		if call.Path != "sh" {
			t.Fatalf("the guest was asked to run %q, want sh", call.Path)
		}
		script := call.Args[1]
		if !strings.Contains(script, quoted) {
			continue
		}
		sawTarget = true
		if strings.Contains(strings.ReplaceAll(script, quoted, ""), "rm -rf /.txt") {
			t.Fatalf("the entry name also appears OUTSIDE its quoting, so it is shell syntax:\n%s", script)
		}
	}
	if !sawTarget {
		t.Fatalf("no command addresses the path as the single-quoted word %q; the guest saw %v",
			quoted, guest.calls)
	}
	if !guest.has(odd) {
		t.Fatalf("a path with shell metacharacters did not land verbatim; guest tree: %v", guest.files())
	}
}

// TestFsWriteGuestRefusalIsA409AndNotA500 pins the error mapping for a write the
// GUEST refuses (a read-only path, a full disk). The path resolved and was
// inside the sandbox, so the guest's answer is a result of this request: 409
// guest_command_failed, the same code fs/mkdir uses, and never one of the SDK's
// resume codes (sandbox.js:35-49).
func TestFsWriteGuestRefusalIsA409AndNotA500(t *testing.T) {
	h := newHarness(t)
	zeros := newContainerGuest()
	zeros.failEveryExec("sh: cannot create: Read-only file system")
	h.srv.SetFileSystem(zeros, h.machines)
	sess := h.create(t, "fs-write-guest-refuses").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "ro.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")},
		{name: "second.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("y")},
		{name: "third.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("z")},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 for a guest refusal; body = %s", rec.Code, rec.Body.String())
	}
	var env daemon.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
	}
	if env.Err.Code != daemon.CodeGuestCommandFailed {
		t.Errorf("error.code = %q, want %q", env.Err.Code, daemon.CodeGuestCommandFailed)
	}
	if !strings.Contains(env.Err.Message, "Read-only file system") {
		t.Errorf("message = %q, want it to carry the guest's stderr", env.Err.Message)
	}
	// The error contract is inherited, not re-asserted: status alone cannot tell
	// a delivery that failed on its FIRST guest call from one that failed after
	// two successes, and this fixture fails every call. What it does pin is that
	// the refusal came from the GUEST path — the container guest saw the calls
	// at all — rather than from a channel that never reached it.
	if len(zeros.calls) == 0 {
		t.Fatal("the guest saw no commands; the refusal did not come from the container")
	}
}

// TestFsWriteRefusesAFileLargerThanTheArgvPayload was the pre-chunking bound:
// anything over guestfs.PayloadMax was refused with a typed 400. That refusal was
// a REGRESSION in accepted input size — the decompression bounds admit 64 MiB and
// the old CopyFile path delivered it — so the file is now CHUNKED across execs
// instead, and the 400 moved to guestfs.MaxEntry.
//
// What remains here is the part of the premise that is still true: the guest
// must never see a message over guestfs.PayloadMax, so the chunks are sized, not
// the file refused. The size boundary itself is pinned by
// fs_write_chunk_test.go (TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum,
// TestFsWriteRefusesAnEntryOneByteOverTheAdmittedMaximum,
// TestFsWritePayloadChunksCoverOneEntry), and the transport fit of every exec in
// both directions by TestFsWritePayloadBoundFitsOneTtrpcMessage.
//
// This asserts the per-EXEC invariant directly over a delivered archive: no
// single exec's base64 payload exceeds the bound, and the file still round-trips.
func TestFsWriteRefusesAFileLargerThanTheArgvPayload(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-oversize").Session.ID

	size := 3 * guestfs.PayloadMax
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "big.bin", typ: tar.TypeReg, mode: 0o644, data: bytes.Repeat([]byte{'x'}, size)},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d for a %d-byte entry at a %d-byte per-exec bound, want 200: it is "+
			"delivered in chunks, not refused; body = %s",
			rec.Code, size, guestfs.PayloadMax, rec.Body.String())
	}
	for i, cmd := range guest.calls {
		for _, arg := range cmd.Args {
			// The payload is the single-quoted word after `printf %s` in an
			// append statement; every other arg is short by construction.
			if !strings.HasPrefix(arg, fsAppendStart) {
				continue
			}
			body := strings.TrimPrefix(arg, fsAppendStart)
			payload, _, ok := cutSingleQuoted(body)
			if !ok {
				t.Fatalf("exec %d is not an append statement: %q", i, arg)
			}
			// base64 of guestfs.PayloadMax is 4/3 of it, rounded up to a quantum.
			if max := (guestfs.PayloadMax + 2) / 3 * 4; len(payload) > max {
				t.Fatalf("exec %d carries a %d-byte payload, over the %d a chunk of %d bytes can "+
					"encode", i, len(payload), max, guestfs.PayloadMax)
			}
		}
	}
	if got := len(guest.tree["/vercel/sandbox/big.bin"]); got != size {
		t.Fatalf("delivered %d bytes, want %d", got, size)
	}
}

// TestFsWritePayloadBoundFitsOneTtrpcMessage ties guestfs.PayloadMax to the thing
// that actually limits it, rather than to a number someone typed.
//
// ttrpc refuses any message over 4 MiB (channel.go:33 of ttrpc v1.2.10, applied
// to the whole proto.Marshal'd ExecProcessRequest by channel.go:145-148). The
// handler's constant is only correct while EVERY request it builds at that size
// still fits. This marshals the real commands for a file of exactly
// guestfs.MaxEntry — i.e. the whole chunked plan, every chunk at the maximum, the
// open and the install — wraps each the way kata.Exec does, and asserts each
// protobuf is under the cap.
//
// It is the counterpart to TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum:
// that one pins the wire behaviour at the bound, this one pins that the bound is
// not a lie about the transport. If ttrpc's cap ever shrinks, or a statement
// grows, this fails before a chunked write turns into a 500 in production.
func TestFsWritePayloadBoundFitsOneTtrpcMessage(t *testing.T) {
	f := guestfs.GuestFile{
		Path:    "/vercel/sandbox/" + strings.Repeat("d", 200) + "/big.bin",
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0xff}, guestfs.MaxEntry),
	}
	cmds, _, err := guestfs.FileWriteCommands(f)
	if err != nil {
		t.Fatalf("guestfs.FileWriteCommands at the bound: %v", err)
	}
	if len(cmds) < 3 {
		t.Fatalf("the plan for a %d-byte entry has %d execs; want open + chunks + install",
			guestfs.MaxEntry, len(cmds))
	}

	const ttrpcMessageMax = 4 << 20 // ttrpc v1.2.10 channel.go:33
	for i, cmd := range cmds {
		req := &agentgrpc.ExecProcessRequest{
			ContainerId: "ctr-1",
			ExecId:      "exec-18446744073709551615",
			Process: &agentgrpc.Process{
				Args: append([]string{cmd.Path}, cmd.Args...),
				Env:  []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
				Cwd:  "/",
				User: &agentgrpc.User{UID: 0, GID: 0},
			},
		}
		raw, err := proto.Marshal(req)
		if err != nil {
			t.Fatalf("marshal exec %d: %v", i, err)
		}
		if len(raw) > ttrpcMessageMax {
			t.Fatalf("exec %d of the plan marshals to %d bytes, over ttrpc's %d-byte message cap "+
				"(channel.go:33): the bound would surface as ResourceExhausted, i.e. a 500, instead "+
				"of a delivered file. Lower guestfs.PayloadMax by at least %d bytes",
				i, len(raw), ttrpcMessageMax, len(raw)-ttrpcMessageMax)
		}
	}
}

// containerGuest is a command.GuestAgent that models a container's filesystem the way
// the guest itself would: the paths fs/write delivers are the paths fs/read
// then reads, because both are addressed inside the container.
//
// It is deliberately NOT a model of the guest shared directory. That is the
// point: a mechanism addressing /run/kata-containers/shared/containers/... would
// have to be modeled as a SEPARATE tree here to be "correct", and it is not —
// the container cannot see it.
type containerGuest struct {
	tree     map[string][]byte
	dirs     map[string]bool
	dirModes map[string]string
	calls    []command.Command
	fail     string

	// failAt fails the Nth exec (1-based) instead of every one, so a test can
	// interrupt a MULTI-EXEC delivery BETWEEN two of its commands.
	failAt    int
	failAtMsg string
	execN     int
	// staged is the /tmp content the chunked path has appended so far, keyed by
	// staging path. It is separate from tree because a staging file is NOT a
	// target: the whole safety claim is that the target appears only on the
	// final rename.
	staged map[string][]byte
	// appends records, per exec, the staging path a chunk was appended to ("" for
	// an exec that appended nothing), so a test can prove an interruption really
	// happened after bytes were written.
	appends []string
}

func newContainerGuest() *containerGuest {
	return &containerGuest{
		tree:     map[string][]byte{},
		dirs:     map[string]bool{"/": true},
		dirModes: map[string]string{},
		staged:   map[string][]byte{},
	}
}

// failExecNumber makes exactly the nth exec (1-based) exit 1 with msg.
func (g *containerGuest) failExecNumber(n int, msg string) { g.failAt, g.failAtMsg = n, msg }

// chunksStaged reports how many chunk appends reached the staging file.
func (g *containerGuest) chunksStaged() int {
	n := 0
	for _, argv := range g.appends {
		if argv != "" {
			n++
		}
	}
	return n
}

// stagedFiles lists the staging paths the guest still holds under /tmp.
func (g *containerGuest) stagedFiles() []string {
	out := make([]string, 0, len(g.staged))
	for p := range g.staged {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (g *containerGuest) WaitReady(context.Context, sandbox.Machine) error { return nil }

func (g *containerGuest) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error {
	return nil
}

// Resume and Sync are on the port now; this guest models the fs routes, which
// call neither.
func (g *containerGuest) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error {
	return nil
}

func (g *containerGuest) Sync(context.Context, sandbox.Machine) error { return nil }

// files lists the paths the guest holds, sorted, for a failure message a reader
// can act on.
func (g *containerGuest) files() []string {
	out := make([]string, 0, len(g.tree))
	for p := range g.tree {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (g *containerGuest) has(p string) bool { _, ok := g.tree[p]; return ok }

// failEveryExec makes every command this guest is asked to run exit 1 with msg,
// so a test can observe what a refusing container does to the archive.
func (g *containerGuest) failEveryExec(msg string) { g.fail = msg }

func (g *containerGuest) Exec(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecResult, error) {
	g.calls = append(g.calls, cmd)
	g.execN++
	if g.fail != "" {
		return command.ExecResult{ExitCode: 1, Stderr: []byte(g.fail)}, nil
	}
	if g.failAt != 0 && g.execN == g.failAt {
		return command.ExecResult{ExitCode: 1, Stderr: []byte(g.failAtMsg)}, nil
	}
	argv := append([]string{cmd.Path}, cmd.Args...)
	switch {
	case cmd.Path == "sh":
		return g.shell(argv), nil
	case cmd.Path == "test":
		// `test -f <path>`, exactly as fs/read issues it.
		if len(cmd.Args) == 2 && cmd.Args[0] == "-f" {
			if g.has(cmd.Args[1]) {
				return command.ExecResult{ExitCode: 0}, nil
			}
			return command.ExecResult{ExitCode: 1}, nil
		}
		return command.ExecResult{ExitCode: 2}, nil
	case cmd.Path == "cat":
		if len(cmd.Args) == 2 && cmd.Args[0] == "--" {
			if data, ok := g.tree[cmd.Args[1]]; ok {
				return command.ExecResult{ExitCode: 0, Stdout: data}, nil
			}
			return command.ExecResult{ExitCode: 1, Stderr: []byte("No such file")}, nil
		}
		return command.ExecResult{ExitCode: 2}, nil
	default:
		return command.ExecResult{ExitCode: 127, Stderr: []byte("not found")}, nil
	}
}

// The delivery statements the model below recognises. They are the ONLY shapes
// the handler may emit, and the ORDER it requires is the only order in which the
// target is guaranteed not to be partially written:
//
//	mkdir -p -- <dir> && : > <staging>
//	printf %s <b64> | base64 -d >> <staging>        (zero or more, in order)
//	chmod -- <mode> <staging> && mv -f -- <staging> <target>
const (
	fsOpenPrefix  = "mkdir -p -- "
	fsOpenTrunc   = " && : > "
	fsAppendStart = "printf %s "
	fsAppendPipe  = " | base64 -d >> "
	fsChmodPrefix = "chmod "
	fsChownPrefix = "chown -- "
	fsOptTerm     = "-- "
	fsMvPrefix    = " && mv -f -- "
	fsRmPrefix    = "rm -f -- "
	fsDirChmod    = " && chmod -- "
)

// shell models the delivery commands the handler is allowed to issue. It is a
// whitelist on purpose: a mechanism this model does not know is refused, so a
// change of delivery cannot pass silently.
//
// The properties it enforces, because a real guest would enforce them and a test
// must not be greener than the guest:
//
//   - A chunk that redirects with `>` instead of `>>` truncates what came
//     before; it is not an append and is refused.
//   - A chunk that names the TARGET as its redirect would put partial bytes at
//     the target; only the staging path is accepted.
//   - An append before the staging file was opened, or after the install, has no
//     meaning; both are refused.
//   - `mv` must move the staging path onto the target, and the target's parent
//     must exist (mv does not create it — that is why the open has a mkdir).
//
// It is a MODEL, not a shell interpreter: it reads the `&&`-joined statements by
// their fixed prefixes, decodes the payload with base64.StdEncoding on the host
// side of the boundary, and installs the bytes.
func (g *containerGuest) shell(argv []string) command.ExecResult {
	if len(argv) != 4 || argv[1] != "-c" || argv[3] != "--" {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected shell shape")}
	}
	script := argv[2]

	switch {
	case strings.HasPrefix(script, fsRmPrefix):
		// The best-effort staging cleanup after a refused delivery.
		g.appends = append(g.appends, "")
		return g.shellRemove(script)
	case strings.HasPrefix(script, fsChmodPrefix):
		// The install: chmod <mode> <staging> && mv -f -- <staging> <target>.
		// Checked first: `chmod -- <mode>` also starts with the open prefix.
		g.appends = append(g.appends, "")
		return g.shellInstall(script)
	case strings.HasPrefix(script, fsOpenPrefix) && strings.Contains(script, fsOpenTrunc):
		g.appends = append(g.appends, "")
		return g.shellOpen(script)
	case strings.HasPrefix(script, fsOpenPrefix) && strings.Contains(script, fsDirChmod):
		// An explicit directory entry: mkdir -p -- <dir> && [chown ... &&] chmod -- <mode> <dir>.
		g.appends = append(g.appends, "")
		return g.shellDir(script)
	case strings.HasPrefix(script, fsAppendStart) && strings.Contains(script, fsAppendPipe):
		return g.shellAppend(script)
	}
	g.appends = append(g.appends, "")
	return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unknown delivery script")}
}

// shellRemove models the best-effort cleanup `rm -f -- <staging>`: the staging
// file is discarded, so the caller sees no litter in /tmp after a refusal.
func (g *containerGuest) shellRemove(script string) command.ExecResult {
	tmp, tail, ok := cutSingleQuoted(strings.TrimPrefix(script, fsRmPrefix))
	if !ok || strings.TrimSpace(tail) != "" {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected rm operand")}
	}
	delete(g.staged, tmp)
	return command.ExecResult{ExitCode: 0}
}

// shellOpen models `mkdir -p -- <dir> && : > <staging>`: the parents are made
// and the staging file is TRUNCATED (not appended to), so a leftover from an
// interrupted earlier attempt cannot prefix this one.
func (g *containerGuest) shellOpen(script string) command.ExecResult {
	dirWord, rest, ok := cutSingleQuoted(strings.TrimPrefix(script, fsOpenPrefix))
	if !ok || !strings.HasPrefix(rest, fsOpenTrunc) {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected open shape")}
	}
	tmp, tail, ok := cutSingleQuoted(strings.TrimPrefix(rest, fsOpenTrunc))
	if !ok || strings.TrimSpace(tail) != "" {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unquoted staging operand")}
	}
	if !g.mkdirP(dirWord) {
		return command.ExecResult{ExitCode: 1, Stderr: []byte("mkdir: cannot create directory")}
	}
	if path.Dir(tmp) != guestfs.TmpDir {
		return command.ExecResult{ExitCode: 127,
			Stderr: []byte("model: the staging file is not under " + guestfs.TmpDir + ": " + tmp)}
	}
	g.staged[tmp] = nil
	return command.ExecResult{ExitCode: 0}
}

// shellDir models an explicit directory entry:
// `mkdir -p -- <dir> && [chown -- <uid>:<gid> <dir> &&] chmod -- <mode> <dir>`.
// It creates the directory and records its mode, so a test can assert the
// chmod actually reached the guest rather than only that an exec happened.
func (g *containerGuest) shellDir(script string) command.ExecResult {
	dir, rest, ok := cutSingleQuoted(strings.TrimPrefix(script, fsOpenPrefix))
	if !ok || !strings.HasPrefix(rest, " && ") {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected directory shape")}
	}
	rest = strings.TrimPrefix(rest, " && ")
	if strings.HasPrefix(rest, fsChownPrefix) {
		owner, after, ok := strings.Cut(strings.TrimPrefix(rest, fsChownPrefix), " ")
		if !ok || owner == "" {
			return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected chown operand")}
		}
		owned, tail, ok := cutSingleQuoted(after)
		if !ok || owned != dir || !strings.HasPrefix(tail, " && ") {
			return command.ExecResult{ExitCode: 127, Stderr: []byte("model: chown does not address the directory")}
		}
		rest = strings.TrimPrefix(tail, " && ")
	}
	if !strings.HasPrefix(rest, fsChmodPrefix+fsOptTerm) {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected directory chmod")}
	}
	mode, quotedDir, ok := strings.Cut(strings.TrimPrefix(rest, fsChmodPrefix+fsOptTerm), " ")
	if !ok || len(mode) != 4 {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected directory chmod operand")}
	}
	target, tail, ok := cutSingleQuoted(quotedDir)
	if !ok || target != dir || strings.TrimSpace(tail) != "" {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: chmod does not address the directory")}
	}
	if !g.mkdirP(dir) {
		return command.ExecResult{ExitCode: 1, Stderr: []byte("mkdir: cannot create directory")}
	}
	g.dirModes[dir] = mode
	return command.ExecResult{ExitCode: 0}
}

// shellAppend models `printf %s '<b64>' | base64 -d >> '<staging>'`.
func (g *containerGuest) shellAppend(script string) command.ExecResult {
	payload, afterPayload, ok := cutSingleQuoted(strings.TrimPrefix(script, fsAppendStart))
	if !ok || !strings.HasPrefix(afterPayload, fsAppendPipe) {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected append shape")}
	}
	tmp, tail, ok := cutSingleQuoted(strings.TrimPrefix(afterPayload, fsAppendPipe))
	if !ok || strings.TrimSpace(tail) != "" {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unquoted append target")}
	}
	if _, opened := g.staged[tmp]; !opened {
		return command.ExecResult{ExitCode: 1,
			Stderr: []byte("sh: cannot create " + tmp + ": No such file or directory")}
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return command.ExecResult{ExitCode: 1, Stderr: []byte("base64: invalid input")}
	}
	if len(data) > guestfs.PayloadMax {
		g.appends = append(g.appends, "")
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: a chunk exceeds guestfs.PayloadMax")}
	}
	g.staged[tmp] = append(g.staged[tmp], data...)
	g.appends = append(g.appends, tmp)
	return command.ExecResult{ExitCode: 0}
}

// shellInstall models `chmod -- <mode> <staging> && mv -f -- <staging> <target>`.
// It is the ONLY statement that makes a target exist, which is the property the
// interruption test asserts against.
func (g *containerGuest) shellInstall(script string) command.ExecResult {
	// `chmod -- <mode> <staging> && mv -f -- <staging> <target>`: the `--` is
	// the option terminator, immediately after the command word.
	rest := strings.TrimPrefix(script, fsChmodPrefix+fsOptTerm)
	i := strings.Index(rest, fsMvPrefix)
	if i < 0 {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected install shape")}
	}
	mode, tmp, ok := strings.Cut(rest[:i], " ")
	if !ok || len(mode) != 4 {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected chmod operand")}
	}
	tmpWord, ok := singleQuoted(tmp)
	if !ok {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unquoted staging operand")}
	}
	// fsMvPrefix includes the leading `&&`, so the source operand starts right
	// after it in `rest`.
	mvBody := rest[i:]
	if !strings.HasPrefix(mvBody, fsMvPrefix) {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unexpected mv prefix")}
	}
	src, dstRest, ok := cutSingleQuoted(strings.TrimPrefix(mvBody, fsMvPrefix))
	if !ok || src != tmpWord {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: mv does not move the staged file")}
	}
	dst, tail, ok := cutSingleQuoted(strings.TrimLeft(dstRest, " "))
	if !ok || strings.TrimSpace(tail) != "" {
		return command.ExecResult{ExitCode: 127, Stderr: []byte("model: unquoted mv destination")}
	}
	if _, opened := g.staged[tmpWord]; !opened {
		return command.ExecResult{ExitCode: 1,
			Stderr: []byte("mv: cannot stat '" + tmpWord + "': No such file or directory")}
	}
	// mv does NOT create the destination's parent: that is the whole reason the
	// open has a mkdir at all. Modelling it as forgiving would let a delivery
	// that forgets to create the directory pass this suite.
	if !g.dirs[path.Dir(dst)] {
		return command.ExecResult{ExitCode: 1,
			Stderr: []byte("mv: cannot move '" + tmpWord + "' to '" + dst + "': No such file or directory")}
	}
	g.tree[dst] = append([]byte(nil), g.staged[tmpWord]...)
	delete(g.staged, tmpWord)
	return command.ExecResult{ExitCode: 0}
}

// cutSingleQuoted reads ONE single-quoted shell word from the front of s and
// returns it with the remainder. It undoes shellQuote's escaped-quote form,
// where a literal `'` inside the word is written `'\”` — close, escaped quote,
// reopen — so a naive scan for the next `'` would end the word early.
func cutSingleQuoted(s string) (word, rest string, ok bool) {
	if !strings.HasPrefix(s, "'") {
		return "", "", false
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if strings.HasPrefix(s[i:], `'\''`) {
			b.WriteByte('\'')
			i += len(`'\''`) - 1
			continue
		}
		if s[i] == '\'' {
			return b.String(), s[i+1:], true
		}
		b.WriteByte(s[i])
	}
	return "", "", false
}

// singleQuoted reads ONE single-quoted shell word and reports whether the whole
// string was exactly that word, undoing shellQuote's escaped-quote form.
func singleQuoted(s string) (string, bool) {
	if len(s) < 2 || s[0] != '\'' || s[len(s)-1] != '\'' {
		return "", false
	}
	body := strings.ReplaceAll(s[1:len(s)-1], `'\''`, "'")
	return body, true
}

// mkdirP creates dir and every missing ancestor.
func (g *containerGuest) mkdirP(dir string) bool {
	for p := path.Clean(dir); ; p = path.Dir(p) {
		if g.dirs[p] {
			return true
		}
		g.dirs[p] = true
		if p == "/" {
			return true
		}
	}
}

var _ command.GuestAgent = (*containerGuest)(nil)
