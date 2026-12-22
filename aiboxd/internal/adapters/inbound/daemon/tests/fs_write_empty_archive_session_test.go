package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"net/http"
	"testing"
)

// TestFsWriteEmptyArchiveStillResolvesTheSession pins that an empty tar.gz is
// a successful no-op only for a session that can be served. The session lookup
// runs before the empty-archive 200, so a nonexistent session is 404 and a
// stopped one is the 410 resume signal rather than a silent success.
func TestFsWriteEmptyArchiveStillResolvesTheSession(t *testing.T) {
	t.Run("nonexistent session is 404", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)

		rec := h.fsWrite(t, "sess_ghost", "/vercel/sandbox", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404; body = %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != httpx.CodeSandboxNotFound {
			t.Errorf("error.code = %q, want %q", code, httpx.CodeSandboxNotFound)
		}
	})

	t.Run("stopped session is 410", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)
		sess := h.servedThenStopped(t, "empty-stopped")

		rec := h.fsWrite(t, sess, "/vercel/sandbox", nil)
		if rec.Code != http.StatusGone {
			t.Fatalf("status = %d, want 410; body = %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != httpx.CodeSandboxStopped {
			t.Errorf("error.code = %q, want %q", code, httpx.CodeSandboxStopped)
		}
	})

	t.Run("active session is 200 and reaches no guest", func(t *testing.T) {
		h := newHarness(t)
		h.srv.SetFileSystem(h.agent, h.machines)
		sess := h.create(t, "empty-active").Session.ID

		rec := h.fsWrite(t, sess, "/vercel/sandbox", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if got := rec.Body.String(); got != "{}" {
			t.Errorf("body = %q, want {}", got)
		}
		if n := len(h.agent.Execs()); n != 0 {
			t.Errorf("empty archive issued %d guest execs, want 0", n)
		}
	})
}
