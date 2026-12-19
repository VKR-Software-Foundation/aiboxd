package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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
// The handler's guard is handlers_fs.go:85-87; this observes it rather than
// quoting it.
func TestFsWriteWithoutAChannelIsTyped501(t *testing.T) {
	h := newHarness(t)
	// newHarness deliberately does NOT call SetFileSystem, which is exactly the
	// fake backend's wiring.
	if h.srv.fs != nil {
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
	wantChunks := fsWriteChunkCount(len("hi"))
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

// fsWrite posts a tar.gz to the session's fs/write route.
func (h *harness) fsWrite(t *testing.T, sessionID, cwd string, entries []tarEntry) *httptest.ResponseRecorder {
	t.Helper()
	body := buildTarGz(t, entries)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(body))
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// tarEntry is the minimal tar fixture this file needs. The external test
// package has an equivalent (fswrite_payload_test.go:356), but it is in
// package httpapi_test and not visible here, and this test is internal on
// purpose: it reads h.srv.fs to prove the unset state before asserting 501.
type tarEntry struct {
	name string
	typ  byte
	mode int64
	data []byte
}

// buildTarGz produces a gzipped tar of the entries.
func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     e.name,
			Mode:     e.mode,
			Typeflag: e.typ,
			Size:     int64(len(e.data)),
		}); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}
