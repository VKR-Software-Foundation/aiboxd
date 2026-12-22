package tests

import (
	"archive/tar"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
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
// The handler's guard is handlers/fs/fs.go; this observes it rather than
// quoting it.
func TestFsWriteWithoutAChannelIsTyped501(t *testing.T) {
	h := newHarness(t)
	// newHarness deliberately does NOT call SetFileSystem, which is exactly the
	// fake backend's wiring.
	sess := h.create(t, "fs-no-channel").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "hello.txt", mode: 0o644, typ: tar.TypeReg, data: []byte("hi")},
	})

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("POST fs/write with no channel: status = %d, want 501; body = %s",
			rec.Code, rec.Body.String())
	}
	var env httpx.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
	}
	if env.Err.Code != httpx.CodeNotImplemented {
		t.Errorf("error.code = %q, want %q: a caller must be able to tell 'not wired' from "+
			"'your archive was bad'", env.Err.Code, httpx.CodeNotImplemented)
	}
	if !strings.Contains(env.Err.Message, "no guest file system is wired") {
		t.Errorf("message = %q, want it to name the unset channel", env.Err.Message)
	}
	if n := len(h.agent.Execs()); n != 0 {
		t.Fatalf("the guest saw %d execs for a request refused as unwired; want 0: %v",
			n, h.agent.Execs())
	}
}

// TestReadAndMkdirAre501UnderTheFakeBackend pins the composition root's rule
// for the two new routes: with the fake backend the setter is never called, so
// both answer a TYPED 501 and no guest call is made.
//
// It is the fs/write rule (handlers/fs/fs.go) applied to the routes that now
// share the channel: the in-memory fake has no guest, and a route that pretended
// to have one would report work that did not happen.
func TestReadAndMkdirAre501UnderTheFakeBackend(t *testing.T) {
	h := newHarness(t)
	// newHarness never calls SetFileSystem — that is the fake backend's wiring.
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
			var env httpx.APIError
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
			}
			if env.Err.Code != httpx.CodeNotImplemented {
				t.Errorf("%s: error.code = %q, want %q", tc.route, env.Err.Code, httpx.CodeNotImplemented)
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
