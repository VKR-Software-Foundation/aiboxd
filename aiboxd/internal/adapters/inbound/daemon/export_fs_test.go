package daemon

import (
	"aiboxd/internal/domain/guestfs"
	"archive/tar"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestFsWriteWithoutAChannelIsTyped501 pins the premise the composition root
// relies on when it leaves SetFileSystem unset for the fake backend.
//
// An unset channel must answer a TYPED 501: not a panic, not a 500, and not a
// success body for bytes that went nowhere. Without this, "leave it unset under
// fake" would be a crash on the first SDK write instead of a statement of what is
// unimplemented — and a 500 would tell the client the server broke rather than
// that the route is unwired.
//
// It also pins that the 501 costs NOTHING in the guest: the guard runs before the
// archive is read, so a refused request issues no exec. That is what makes the
// fake backend honest rather than merely noisy.
//
// The handler's guard is handlers/fs.go:60-62; this observes it rather than
// quoting it.
func TestFsWriteWithoutAChannelIsTyped501(t *testing.T) {
	h := newHarness(t)
	// newHarness deliberately does NOT call SetFileSystem, which is exactly the
	// fake backend's wiring.
	if h.srv.deps.Fs != nil {
		t.Fatal("the harness wired a guest channel; this test is about the unset state")
	}
	sess := h.create(t, "fs-no-channel").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "hello.txt", mode: 0o644, typ: tar.TypeReg, data: []byte("hi")},
	})

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("POST fs/write with no channel: status = %d, want 501; body = %s",
			rec.Code, rec.Body.String())
	}
	var env APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
	}
	if env.Err.Code != CodeNotImplemented {
		t.Errorf("error.code = %q, want %q: a caller must be able to tell 'not wired' from "+
			"'your archive was bad'", env.Err.Code, CodeNotImplemented)
	}
	if !strings.Contains(env.Err.Message, "no guest file system is wired") {
		t.Errorf("message = %q, want it to name the unset channel", env.Err.Message)
	}
	if n := len(h.agent.Execs()); n != 0 {
		t.Fatalf("the guest saw %d execs for a request refused as unwired; want 0: %v",
			n, h.agent.Execs())
	}
}

// TestFsWriteWithAChannelReachesIt is the control: the same request, with a
// channel wired, must reach it. Without it the test above could pass because the
// handler 501s for an unrelated reason.
func TestFsWriteWithAChannelReachesIt(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-with-channel").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "hello.txt", mode: 0o644, typ: tar.TypeReg, data: []byte("hi")},
	})

	if rec.Code != http.StatusOK {
		t.Fatalf("POST fs/write with a channel: status = %d, want 200; body = %s",
			rec.Code, rec.Body.String())
	}
	execs := h.agent.Execs()
	// A file's delivery is open, one chunk per payload, install — three execs for
	// a two-byte file, all `sh`, all inside the container. Derived from the bound
	// rather than pinned at 3, so a transport-driven change to the payload bound
	// does not have to be re-applied here.
	wantChunks := guestfs.ChunkCount(len("hi"))
	if want := wantChunks + 2; len(execs) != want {
		t.Fatalf("the guest saw %d execs, want %d (open, %d chunk(s), install) per file: %v",
			len(execs), want, wantChunks, execs)
	}
	for i, e := range execs {
		if e.Path != "sh" {
			t.Fatalf("exec %d ran %q, want sh: the bytes must be delivered by exec inside the "+
				"container", i, e.Path)
		}
	}
	if !strings.Contains(execs[2].Args[1], "/vercel/sandbox/hello.txt") {
		t.Fatalf("the install command does not address /vercel/sandbox/hello.txt: %v", execs[2].Args)
	}
}

// TestReadAndMkdirAre501UnderTheFakeBackend pins the composition root's rule
// for the two new routes: with the fake backend the setter is never called, so
// both answer a TYPED 501 and no guest call is made.
//
// It is the fs/write rule (handlers/fs.go:60-62) applied to the routes that now
// share the channel: the in-memory fake has no guest, and a route that pretended
// to have one would report work that did not happen.
func TestReadAndMkdirAre501UnderTheFakeBackend(t *testing.T) {
	h := newHarness(t)
	// newHarness never calls SetFileSystem — that is the fake backend's wiring.
	if h.srv.deps.Fs != nil {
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
