package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postFsJSONBody posts to an fs JSON route with a body installed after the
// request is built, so httptest cannot buffer or inspect the reader before the
// handler runs.
func postFsJSONBody(t *testing.T, h *harness, route, sessionID string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/"+sessionID+"/"+route, nil)
	req.Body = io.NopCloser(body)
	req.ContentLength = -1
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// TestFsReadAndMkdirResolveSessionBeforeDecodingBody pins that fs/read and
// fs/mkdir resolve the session before decoding the JSON body: a ghost or stopped
// session answers 404/410 without the body being read, while a malformed body on
// an active session is still the caller's 400.
func TestFsReadAndMkdirResolveSessionBeforeDecodingBody(t *testing.T) {
	for _, route := range []string{"fs/read", "fs/mkdir"} {
		base := strings.ReplaceAll(route, "/", "-")

		t.Run(route+"/unknown session is 404 before decode", func(t *testing.T) {
			h := newHarness(t)
			h.wireExec(&wireAgent{})
			body := &bodyMustNotBeRead{}

			rec := postFsJSONBody(t, h, route, "sess_ghost", body)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body = %s", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != httpx.CodeSandboxNotFound {
				t.Errorf("error.code = %q, want %q", code, httpx.CodeSandboxNotFound)
			}
			if body.reads != 0 {
				t.Errorf("the handler read the request body %d time(s) before refusing an unknown "+
					"session; want 0 reads", body.reads)
			}
		})

		t.Run(route+"/stopped session is 410 before decode", func(t *testing.T) {
			h := newHarness(t)
			a := h.wireExec(&wireAgent{})
			sess := h.servedThenStopped(t, base+"-stopped")
			body := &bodyMustNotBeRead{}

			rec := postFsJSONBody(t, h, route, sess, body)

			if rec.Code != http.StatusGone {
				t.Fatalf("status = %d, want 410; body = %s", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != httpx.CodeSandboxStopped {
				t.Errorf("error.code = %q, want %q", code, httpx.CodeSandboxStopped)
			}
			if body.reads != 0 {
				t.Errorf("the handler read the request body %d time(s) before refusing a stopped "+
					"session; want 0 reads", body.reads)
			}
			if len(a.calls) != 0 {
				t.Errorf("the guest saw %d commands for a stopped session; want 0: %v",
					len(a.calls), a.argv())
			}
		})

		t.Run(route+"/active session malformed body is still 400", func(t *testing.T) {
			h := newHarness(t)
			h.wireExec(&wireAgent{})
			sess := h.create(t, base+"-malformed").Session.ID

			rec := postFsJSONBody(t, h, route, sess, strings.NewReader(`{"path":`))

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != httpx.CodeBadRequest {
				t.Errorf("error.code = %q, want %q", code, httpx.CodeBadRequest)
			}
		})
	}
}
