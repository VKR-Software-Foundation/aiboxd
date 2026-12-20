package tests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/contexts/guestfs"
)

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
// package tests and not visible here, and this test is internal on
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
