package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/ports"
)

// The fs/read and fs/mkdir routes, asserted against the SDK's contract.
//
// Everything below is taken from the pinned SDK, not from the fs/write handler:
//
//   - api-client.js:410-437 (readFile): POST .../fs/read, body {path, cwd}.
//     `response.status === 404` returns null (:419), the content-type must
//     INCLUDE "application/octet-stream" (:420-421), and the body is the raw
//     bytes (:435-436) — not JSON, and an empty body is a legal 200.
//   - api-client.js:338-347 (mkDir): POST .../fs/mkdir, body {path, cwd},
//     parsed as EmptyResponse = z.object({}) (validators.js:164).
//   - utils/normalizePath.js:17-19: a RELATIVE path resolves against cwd, an
//     ABSOLUTE path is used as given. cwd must itself be absolute or the SDK
//     throws locally, so it never sends one that is not.
//   - session.js:345-352 / sandbox.js:684-686 and session.js:379-387: the
//     session-level methods send path (and cwd for readFile) with NO cwd for
//     mkDir — the protocol leaves cwd undefined there.
//
// The last two are why TestReadResolvesLikeNormalizePath does not simply read
// back what the handler produced: it computes the expected path the way
// normalizePath does and compares that.

// fsRead issues POST .../fs/read with the body the SDK sends.
func (h *harness) fsRead(t *testing.T, sessionID, path, cwd string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/fs/read", fsPathBody(t, path, cwd))
}

// fsMkdir issues POST .../fs/mkdir with the body the SDK sends.
func (h *harness) fsMkdir(t *testing.T, sessionID, path, cwd string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/fs/mkdir", fsPathBody(t, path, cwd))
}

// fsPathBody marshals {path, cwd}. An empty cwd is OMITTED: JSON.stringify
// drops an undefined property (api-client.js:343-344, :415-416), so a request
// carrying `"cwd":""` is not one the SDK can produce and must not be the
// fixture a test relies on.
func fsPathBody(t *testing.T, path, cwd string) []byte {
	t.Helper()
	body := map[string]string{"path": path}
	if cwd != "" {
		body["cwd"] = cwd
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal fs body: %v", err)
	}
	return b
}

// wireAgent is a ports.Agent that answers Exec from a function, so a test can
// observe the EXACT command the handler issued and answer the way a guest
// would. It is not the package fake: the fake's Exec returns one constant
// result, which cannot express "cat succeeds for this path and fails for that
// one".
type wireAgent struct {
	calls  []ports.Command
	answer func(ports.Command) ports.ExecResult
}

func (a *wireAgent) WaitReady(context.Context, ports.Machine) error { return nil }

func (a *wireAgent) Provision(context.Context, ports.Machine, ports.GuestSpec) error { return nil }

// Resume and Sync are Provision's and the disk's siblings on the port; this
// double is about the fs routes, which never call them.
func (a *wireAgent) Resume(context.Context, ports.Machine, ports.GuestSpec) error { return nil }

func (a *wireAgent) Sync(context.Context, ports.Machine) error { return nil }

func (a *wireAgent) Exec(_ context.Context, _ ports.Machine, cmd ports.Command) (ports.ExecResult, error) {
	a.calls = append(a.calls, cmd)
	if a.answer == nil {
		return ports.ExecResult{}, nil
	}
	return a.answer(cmd), nil
}

var _ ports.Agent = (*wireAgent)(nil)

// argv returns the command as one space-joined string, which is what the
// assertions read: "does this carry `mkdir -p` and the resolved path".
func (a *wireAgent) argv() []string {
	out := make([]string, 0, len(a.calls))
	for _, c := range a.calls {
		out = append(out, strings.Join(append([]string{c.Path}, c.Args...), " "))
	}
	return out
}

// wireExec wires a wireAgent as the fs channel and returns it.
func (h *harness) wireExec(a *wireAgent) *wireAgent {
	h.srv.SetFileSystem(a, h.machines)
	return a
}

// TestMkdirCreatesTheDirectoryInTheGuest pins fs/mkdir's whole contract: the
// success body is exactly `{}` (EmptyResponse, validators.js:164), and the
// command the guest is asked to run is `mkdir -p <resolved path>`.
//
// -p is part of the contract, not a convenience: the SDK's mkDir is called for
// a directory that may already exist, so an EEXIST failure would turn a
// successful request into an error.
func TestMkdirCreatesTheDirectoryInTheGuest(t *testing.T) {
	h := newHarness(t)
	a := h.wireExec(&wireAgent{})
	sess := h.create(t, "fs-mkdir").Session.ID

	rec := h.fsMkdir(t, sess, "/vercel/sandbox/newdir", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("POST fs/mkdir: status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	// Exactly "{}": the SDK parses this with z.object({}) and any other field
	// would be a shape the real API never sends.
	if got := rec.Body.String(); got != "{}" {
		t.Errorf("fs/mkdir body = %q, want exactly %q (EmptyResponse, validators.js:164)", got, "{}")
	}
	if len(a.calls) != 1 {
		t.Fatalf("the guest saw %d commands, want exactly 1: %v", len(a.calls), a.argv())
	}
	if want := "mkdir -p /vercel/sandbox/newdir"; a.argv()[0] != want {
		t.Errorf("guest command = %q, want %q", a.argv()[0], want)
	}
}

// TestMkdirIsIdempotentOnAnExistingDirectory: `mkdir -p` exits 0 for a
// directory that is already there, so the route answers 200 rather than
// surfacing the guest's EEXIST. This is the reason for -p and is asserted
// separately from the command's spelling.
func TestMkdirIsIdempotentOnAnExistingDirectory(t *testing.T) {
	h := newHarness(t)
	h.wireExec(&wireAgent{answer: func(ports.Command) ports.ExecResult {
		// What a real guest exits with for `mkdir -p` on an existing dir.
		return ports.ExecResult{ExitCode: 0}
	}})
	sess := h.create(t, "fs-mkdir-exists").Session.ID

	for i := 0; i < 2; i++ {
		rec := h.fsMkdir(t, sess, "/vercel/sandbox/newdir", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("fs/mkdir call %d: status = %d, want 200; body = %s",
				i+1, rec.Code, rec.Body.String())
		}
	}
}

// TestMkdirRejectsMissingPath: an empty path is a 400 and no command is issued.
// `mkdir -p ""` would be the guest's own error, and the client would be told
// about a problem it can see without a guest.
func TestMkdirRejectsMissingPath(t *testing.T) {
	h := newHarness(t)
	a := h.wireExec(&wireAgent{})
	sess := h.create(t, "fs-mkdir-nopath").Session.ID

	rec := h.fsMkdir(t, sess, "", "")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("fs/mkdir with no path: status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if len(a.calls) != 0 {
		t.Fatalf("a command was issued for a request with no path: %v", a.argv())
	}
}

// TestMkdirRejectsTraversal: a path that leaves the sandbox root is refused
// with 400 and no exec. The containment rule is stated in resolveGuestPath.
//
// The paths are ABSOLUTE on purpose. A relative path with no cwd cannot be
// resolved at all (resolveGuestPath refuses it as bad_request before resolution),
// so it never reaches the containment check — asserting a traversal code for it
// would pin an implementation order rather than the escape rule. The absolute
// cases are the ones where Clean would otherwise fold the climb away.
func TestMkdirRejectsTraversal(t *testing.T) {
	h := newHarness(t)
	a := h.wireExec(&wireAgent{})
	sess := h.create(t, "fs-mkdir-escape").Session.ID

	for _, path := range []string{
		"/../../etc/x",           // absolute, walks above the root
		"/vercel/../../etc",      // absolute, walks above the root from a real dir
		"/../../../../../../etc", // absolute, far above the root
		"/..",                    // absolute, one step above the root
	} {
		t.Run(path, func(t *testing.T) {
			rec := h.fsMkdir(t, sess, path, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("fs/mkdir %q: status = %d, want 400; body = %s",
					path, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodePathEscapesBase {
				t.Errorf("fs/mkdir %q: error.code = %q, want %q", path, code, CodePathEscapesBase)
			}
		})
	}
	if len(a.calls) != 0 {
		t.Fatalf("an escaping path reached the guest: %v", a.argv())
	}
}

// TestMkdirAllowsACwdRelativePathThatClimbsButStaysInside: the containment rule
// is the container root, not the cwd.
//
// The brief states it plainly — "the sandbox root is the container root /". So
// `../../etc` from cwd /vercel/sandbox resolves to /etc, which is INSIDE the
// sandbox, and refusing it would be over-refusal: nonsensical for a caller who
// named an absolute path that clean() folds the same way. What must be refused is
// climbing above "/", which TestMkdirRejectsTraversal covers with /.. and
// /../../etc/x.
//
// This test exists because the alternative — treating cwd as the containment
// base — is the tempting wrong rule: it would accept the absolute escapes in
// neither direction and would reject the SDK's own /tmp/hello.txt read.
func TestMkdirAllowsACwdRelativePathThatClimbsButStaysInside(t *testing.T) {
	h := newHarness(t)
	a := h.wireExec(&wireAgent{})
	sess := h.create(t, "fs-mkdir-cwd-inside").Session.ID

	rec := h.fsMkdir(t, sess, "../../etc", "/vercel/sandbox")

	if rec.Code != http.StatusOK {
		t.Fatalf("fs/mkdir ../../etc from /vercel/sandbox: status = %d, want 200 "+
			"(it resolves to /etc, which is inside the container root); body = %s",
			rec.Code, rec.Body.String())
	}
	if len(a.calls) != 1 {
		t.Fatalf("the guest saw %d commands, want 1: %v", len(a.calls), a.argv())
	}
	if want := "mkdir -p /etc"; a.argv()[0] != want {
		t.Errorf("guest command = %q, want %q", a.argv()[0], want)
	}
}

// TestRelativePathWithoutACwdIsRefused: a relative path with no cwd has no
// meaning the SDK defines, so it is a 400 and reaches no guest. It is NOT a
// traversal refusal: nothing was resolved, so nothing escaped.
func TestRelativePathWithoutACwdIsRefused(t *testing.T) {
	for _, route := range []string{"fs/read", "fs/mkdir"} {
		t.Run(route, func(t *testing.T) {
			h := newHarness(t)
			a := h.wireExec(&wireAgent{})
			sess := h.create(t, "fs-nocwd").Session.ID

			rec := h.post(t, "/v2/sandboxes/sessions/"+sess+"/"+route,
				fsPathBody(t, "relative/file", ""))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s with a relative path and no cwd: status = %d, want 400; body = %s",
					route, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodeBadRequest {
				t.Errorf("%s: error.code = %q, want %q", route, code, CodeBadRequest)
			}
			if len(a.calls) != 0 {
				t.Fatalf("%s reached the guest without a cwd: %v", route, a.argv())
			}
		})
	}
}

// TestReadReturnsRawBytesWithOctetStream: the response is the file's bytes,
// EXACTLY, under a content-type that CONTAINS application/octet-stream
// (api-client.js:420-421 checks `includes`, :435-436 returns the body).
//
// The fixture is deliberately not UTF-8: 0x00 0xff 0xfe survives only if the
// bytes travel through the api and the handler untouched. A handler that
// JSON-encoded the content, or a guest command whose output was decoded as
// text, fails this.
func TestReadReturnsRawBytesWithOctetStream(t *testing.T) {
	raw := []byte{0x00, 0xff, 0xfe, 'h', 'i', '\n', 0x00}

	h := newHarness(t)
	h.wireExec(&wireAgent{answer: func(ports.Command) ports.ExecResult {
		return ports.ExecResult{ExitCode: 0, Stdout: raw}
	}})
	sess := h.create(t, "fs-read-bytes").Session.ID

	rec := h.fsRead(t, sess, "/vercel/sandbox/notes/blob.bin", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("POST fs/read: status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/octet-stream") {
		t.Fatalf("Content-Type = %q, want it to CONTAIN application/octet-stream "+
			"(api-client.js:420-421)", ct)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, raw) {
		t.Fatalf("body = % x, want exactly % x: the bytes must survive the round trip", got, raw)
	}
}

// TestReadResolvesLikeNormalizePath asserts the resolved path against the SDK's
// RULE rather than against whatever the handler computed.
//
// normalizePath.js:19 is `path.posix.isAbsolute(filePath) ? normalize(filePath)
// : join(cwd, filePath)`. The expectations below are that expression evaluated
// by hand in posix terms — they would not change if the handler were rewritten,
// which is the property the fswrite_payload_test bug lacked.
func TestReadResolvesLikeNormalizePath(t *testing.T) {
	cases := []struct {
		name string
		path string
		cwd  string
		want string
	}{
		{
			name: "absolute path is used as given",
			path: "/tmp/hello.txt",
			cwd:  "",
			want: "/tmp/hello.txt",
		},
		{
			name: "relative path joins the cwd the request sent",
			path: "notes/README.md",
			cwd:  "/vercel/project",
			want: "/vercel/project/notes/README.md",
		},
		{
			// join(/vercel/sandbox, ../notes/x) === /vercel/notes/x, exactly as
			// posix join does; it is still inside the root and so is accepted.
			name: "relative path with .. is cleaned, not refused",
			path: "../notes/x",
			cwd:  "/vercel/sandbox",
			want: "/vercel/notes/x",
		},
		{
			// An absolute path plus .. normalizes: normalize("/a/../b") = "/b".
			name: "absolute path is normalized",
			path: "/vercel/sandbox/../other/file",
			cwd:  "",
			want: "/vercel/other/file",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			a := h.wireExec(&wireAgent{})
			sess := h.create(t, "fs-read-resolve").Session.ID

			rec := h.fsRead(t, sess, tc.path, tc.cwd)
			if rec.Code != http.StatusOK {
				t.Fatalf("fs/read %q cwd %q: status = %d, want 200; body = %s",
					tc.path, tc.cwd, rec.Code, rec.Body.String())
			}
			if len(a.calls) != 2 {
				t.Fatalf("the guest saw %d commands, want 2 (test -f then cat): %v", len(a.calls), a.argv())
			}
			cat := a.calls[1]
			argv := append([]string{cat.Path}, cat.Args...)
			if !contains(argv, tc.want) {
				t.Fatalf("guest argv = %q, want it to carry %q "+
					"(normalizePath.js:19: isAbsolute(path) ? normalize(path) : join(cwd, path))",
					argv, tc.want)
			}
		})
	}
}

// TestReadMissingFileIs404NotError: api-client.js:419 returns null when the
// transport status is 404, so "no such file" is a 404.
//
// MUTATION THIS GUARDS: answer 500 (or any other status) instead -> red. The
// status is what the SDK branches on, so nothing else substitutes for it.
func TestReadMissingFileIs404NotError(t *testing.T) {
	h := newHarness(t)
	h.wireExec(&wireAgent{answer: func(ports.Command) ports.ExecResult {
		// What `test -f`/`cat` reports for a path that is not there.
		return ports.ExecResult{ExitCode: 1}
	}})
	sess := h.create(t, "fs-read-missing").Session.ID

	rec := h.fsRead(t, sess, "/vercel/sandbox/nope.txt", "")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("fs/read of a missing file: status = %d, want 404 "+
			"(api-client.js:419 returns null on 404); body = %s",
			rec.Code, rec.Body.String())
	}
	// A client reading error.code must not be told the SANDBOX is missing: the
	// sandbox was just created and answered.
	if code := errorCode(t, rec); code == CodeSandboxNotFound {
		t.Fatalf("fs/read of a missing file: error.code = %q; a client would conclude the "+
			"sandbox is missing", code)
	}
}

// TestReadReportsAnUnreadableFileAsAnError: exit 2 is `test -f` reporting that
// the path cannot be read as a file, which is not "not found" and must not be a
// 404. It is the request being refused, not the file being absent.
func TestReadReportsAnUnreadableFileAsAnError(t *testing.T) {
	h := newHarness(t)
	h.wireExec(&wireAgent{answer: func(ports.Command) ports.ExecResult {
		return ports.ExecResult{ExitCode: 2, Stderr: []byte("not readable")}
	}})
	sess := h.create(t, "fs-read-unreadable").Session.ID

	rec := h.fsRead(t, sess, "/vercel/sandbox/dir", "")

	if rec.Code == http.StatusOK || rec.Code == http.StatusNotFound {
		t.Fatalf("fs/read of an unreadable path: status = %d, want a typed error "+
			"that is neither 200 nor 404; body = %s", rec.Code, rec.Body.String())
	}
}

// TestReadEmptyFileIs200WithAnEmptyBody: api-client.js:435-436 returns null for
// a null body, so an empty file is legitimately an empty 200.
func TestReadEmptyFileIs200WithAnEmptyBody(t *testing.T) {
	h := newHarness(t)
	h.wireExec(&wireAgent{answer: func(ports.Command) ports.ExecResult {
		return ports.ExecResult{ExitCode: 0}
	}})
	sess := h.create(t, "fs-read-empty").Session.ID

	rec := h.fsRead(t, sess, "/vercel/sandbox/empty", "")

	if rec.Code != http.StatusOK {
		t.Fatalf("fs/read of an empty file: status = %d, want 200; body = %s",
			rec.Code, rec.Body.String())
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("fs/read of an empty file: body is %d bytes, want 0", rec.Body.Len())
	}
}

// TestReadRejectsMissingPath: no path is a 400, and no exec is issued.
func TestReadRejectsMissingPath(t *testing.T) {
	h := newHarness(t)
	a := h.wireExec(&wireAgent{})
	sess := h.create(t, "fs-read-nopath").Session.ID

	rec := h.fsRead(t, sess, "", "")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("fs/read with no path: status = %d, want 400; body = %s",
			rec.Code, rec.Body.String())
	}
	if len(a.calls) != 0 {
		t.Fatalf("a command was issued for a request with no path: %v", a.argv())
	}
}

// TestReadRejectsTraversal: an escaping path is refused before any exec.
func TestReadRejectsTraversal(t *testing.T) {
	h := newHarness(t)
	a := h.wireExec(&wireAgent{})
	sess := h.create(t, "fs-read-escape").Session.ID

	for _, path := range []string{
		"/../../etc/passwd",
		"/vercel/../../etc/passwd",
		"/../../../../../../etc/shadow",
		"/..",
	} {
		t.Run(path, func(t *testing.T) {
			rec := h.fsRead(t, sess, path, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("fs/read %q: status = %d, want 400; body = %s",
					path, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodePathEscapesBase {
				t.Errorf("fs/read %q: error.code = %q, want %q", path, code, CodePathEscapesBase)
			}
		})
	}
	if len(a.calls) != 0 {
		t.Fatalf("an escaping path reached the guest: %v", a.argv())
	}
}

// TestReadAndMkdirAre501UnderTheFakeBackend pins the composition root's rule
// for the two new routes: with the fake backend the setter is never called, so
// both answer a TYPED 501 and no guest call is made.
//
// It is the fs/write rule (handlers_fs.go:85-87) applied to the routes that now
// share the channel: the in-memory fake has no guest, and a route that pretended
// to have one would report work that did not happen.
func TestReadAndMkdirAre501UnderTheFakeBackend(t *testing.T) {
	h := newHarness(t)
	// newHarness never calls SetFileSystem — that is the fake backend's wiring.
	if h.srv.fs != nil {
		t.Fatal("the harness wired a file system; this test is about the unset state")
	}
	sess := h.create(t, "fs-unwired").Session.ID

	for _, tc := range []struct {
		route string
		call  func(*harness, *testing.T, string) *httptest.ResponseRecorder
	}{
		{"fs/read", func(h *harness, t *testing.T, s string) *httptest.ResponseRecorder {
			return h.fsRead(t, s, "/vercel/sandbox/x", "")
		}},
		{"fs/mkdir", func(h *harness, t *testing.T, s string) *httptest.ResponseRecorder {
			return h.fsMkdir(t, s, "/vercel/sandbox/x", "")
		}},
	} {
		t.Run(tc.route, func(t *testing.T) {
			rec := tc.call(h, t, sess)
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("POST %s with no file system: status = %d, want 501; body = %s",
					tc.route, rec.Code, rec.Body.String())
			}
			var env APIError
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
			}
			if env.Err.Code != CodeNotImplemented {
				t.Errorf("%s: error.code = %q, want %q", tc.route, env.Err.Code, CodeNotImplemented)
			}
			if !strings.Contains(env.Err.Message, "no guest file system is wired") {
				t.Errorf("%s: message = %q, want it to name the unset channel", tc.route, env.Err.Message)
			}
		})
	}
	// The fake agent never saw a command, which is the other half of the claim.
	if execs := h.agentExecs(); execs != 0 {
		t.Fatalf("the fake agent ran %d commands across both 501 routes, want 0", execs)
	}
}

// TestReadAndMkdirAre409OnAStoppedSandbox: the state rule is the one every
// other session route applies — the stopped sandbox answers with the resume
// signal, 410 sandbox_stopped.
func TestReadAndMkdirAre409OnAStoppedSandbox(t *testing.T) {
	for _, route := range []string{"fs/read", "fs/mkdir"} {
		t.Run(route, func(t *testing.T) {
			h := newHarness(t)
			a := h.wireExec(&wireAgent{})
			h.create(t, "stopped")
			h.stop(t, "sess_stopped")

			body := fsPathBody(t, "/vercel/sandbox/x", "")
			rec := h.post(t, "/v2/sandboxes/sessions/sess_stopped/"+route, body)

			if rec.Code != http.StatusGone {
				t.Fatalf("%s on a stopped sandbox: status = %d, want 410; body = %s",
					route, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodeSandboxStopped {
				t.Errorf("%s: error.code = %q, want %q", route, code, CodeSandboxStopped)
			}
			if len(a.calls) != 0 {
				t.Fatalf("%s reached the guest for a stopped sandbox: %v", route, a.argv())
			}
		})
	}
}

// TestReadAndMkdirAre404ForAnUnknownSandbox: the named 404 every session route
// uses (sessionLookup).
func TestReadAndMkdirAre404ForAnUnknownSandbox(t *testing.T) {
	for _, route := range []string{"fs/read", "fs/mkdir"} {
		t.Run(route, func(t *testing.T) {
			h := newHarness(t)
			h.wireExec(&wireAgent{})

			body := fsPathBody(t, "/vercel/sandbox/x", "")
			rec := h.post(t, "/v2/sandboxes/sessions/sess_ghost/"+route, body)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s for an unknown session: status = %d, want 404; body = %s",
					route, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodeSandboxNotFound {
				t.Errorf("%s: error.code = %q, want %q", route, code, CodeSandboxNotFound)
			}
		})
	}
}

// agentExecs counts the commands the fake agent has run, which is how "no guest
// call was issued" is observed on the harness's own agent.
func (h *harness) agentExecs() int {
	return len(h.agent.Execs())
}

// contains reports whether want is one of argv.
func contains(argv []string, want string) bool {
	for _, a := range argv {
		if a == want {
			return true
		}
	}
	return false
}

// TestPathEscapesBaseIsNotAResumeSignal keeps the traversal refusal inside the
// set of statuses the SDK does not retry: it is a 400, and 400 is not a resume
// code (sandbox.js:35-49).
func TestPathEscapesBaseIsNotAResumeSignal(t *testing.T) {
	if resumeSignalCodes[CodePathEscapesBase] {
		t.Fatalf("%q is a resume signal; the traversal refusal must not be", CodePathEscapesBase)
	}
	if statusForCode(CodePathEscapesBase) != http.StatusBadRequest {
		t.Fatalf("statusForCode(%q) = %d, want 400", CodePathEscapesBase, statusForCode(CodePathEscapesBase))
	}
}
