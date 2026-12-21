package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// bodyMustNotBeRead is a request body that records whether the handler read it
// and fails loudly if it did. A ghost or stopped session must be refused before
// any attacker-controlled bytes are decompressed or decoded, so the count is
// asserted to be zero.
type bodyMustNotBeRead struct {
	reads int
}

func (b *bodyMustNotBeRead) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("request body must not be read before the session lookup")
}

// postFsWriteBody posts to fs/write with a body installed after the request is
// built, so httptest cannot buffer or inspect the reader before the handler runs.
func postFsWriteBody(t *testing.T, h *harness, sessionID string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/"+sessionID+"/fs/write", nil)
	req.Body = io.NopCloser(body)
	req.ContentLength = -1
	req.Header.Set("x-cwd", "/vercel/sandbox")
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// TestFsWriteRefusesUnknownAndStoppedSessionsBeforeDecompressing pins the order
// of the fs/write handler: the 501 guard, the x-cwd checks, the session lookup,
// and only then the tar/gzip decode.
//
// A caller naming a nonexistent or stopped session must get the state table's
// answer without the daemon pulling or decompressing the archive. The body here
// fails on its first Read, so the old decode-first order answers 400 instead of
// 404/410 and the read count is non-zero.
func TestFsWriteRefusesUnknownAndStoppedSessionsBeforeDecompressing(t *testing.T) {
	t.Run("unknown session is 404 without reading the body", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)
		body := &bodyMustNotBeRead{}

		rec := postFsWriteBody(t, h, "sess_ghost", body)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404; body = %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != daemon.CodeSandboxNotFound {
			t.Errorf("error.code = %q, want %q", code, daemon.CodeSandboxNotFound)
		}
		if body.reads != 0 {
			t.Errorf("the handler read the request body %d time(s) before refusing an unknown session; "+
				"want 0 reads", body.reads)
		}
	})

	t.Run("stopped session is 410 without reading the body", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)
		sess := h.servedThenStopped(t, "write-stopped")
		body := &bodyMustNotBeRead{}

		rec := postFsWriteBody(t, h, sess, body)

		if rec.Code != http.StatusGone {
			t.Fatalf("status = %d, want 410; body = %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != daemon.CodeSandboxStopped {
			t.Errorf("error.code = %q, want %q", code, daemon.CodeSandboxStopped)
		}
		if body.reads != 0 {
			t.Errorf("the handler read the request body %d time(s) before refusing a stopped session; "+
				"want 0 reads", body.reads)
		}
	})

	t.Run("malformed archive on an active session is still 400", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)
		sess := h.create(t, "write-malformed-active").Session.ID

		rec := postFsWriteBody(t, h, sess, bytes.NewReader([]byte("not a gzip archive")))

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != daemon.CodeBadRequest {
			t.Errorf("error.code = %q, want %q", code, daemon.CodeBadRequest)
		}
	})

	t.Run("malformed archive on a stopped session answers 410", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)
		sess := h.servedThenStopped(t, "write-malformed-stopped")

		rec := postFsWriteBody(t, h, sess, bytes.NewReader([]byte("not a gzip archive")))

		if rec.Code != http.StatusGone {
			t.Fatalf("status = %d, want 410 (the state table wins over archive decode); body = %s",
				rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != daemon.CodeSandboxStopped {
			t.Errorf("error.code = %q, want %q", code, daemon.CodeSandboxStopped)
		}
	})
}
