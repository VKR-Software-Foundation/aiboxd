package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"net/http"
	"strings"
	"testing"
)

// TestEscapeRefusalsDistinguishAbsoluteFromResolvedPaths pins the two messages
// resolveGuestPath emits for *guestfs.PathEscapesBaseError: an absolute path
// that climbs above the sandbox root is described as escaping it, while a
// relative path that resolves outside through cwd is described as resolving
// outside the sandbox.
func TestEscapeRefusalsDistinguishAbsoluteFromResolvedPaths(t *testing.T) {
	cases := []struct {
		name    string
		path    string
		cwd     string
		wantMsg string
	}{
		{
			name:    "absolute path climbs above root",
			path:    "/../../etc/x",
			cwd:     "",
			wantMsg: "escapes the sandbox root",
		},
		{
			name:    "relative path resolves outside sandbox",
			path:    "../../../../etc/x",
			cwd:     "/vercel/sandbox",
			wantMsg: "resolves outside the sandbox",
		},
	}
	for _, tc := range cases {
		for _, route := range []string{"fs/read", "fs/mkdir"} {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				h := newHarness(t)
				a := h.wireExec(&wireAgent{})
				sess := h.create(t, "escape-msg").Session.ID

				rec := h.post(t, "/v2/sandboxes/sessions/"+sess+"/"+route,
					fsPathBody(t, tc.path, tc.cwd))
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("%s %q: status = %d, want 400; body = %s",
						route, tc.path, rec.Code, rec.Body.String())
				}
				if code := errorCode(t, rec); code != httpx.CodePathEscapesBase {
					t.Errorf("%s %q: error.code = %q, want %q",
						route, tc.path, code, httpx.CodePathEscapesBase)
				}
				if msg := errorMessage(t, rec); !strings.Contains(msg, tc.wantMsg) {
					t.Errorf("%s %q: message = %q, want it to contain %q",
						route, tc.path, msg, tc.wantMsg)
				}
				if len(a.calls) != 0 {
					t.Fatalf("%s %q reached the guest: %v", route, tc.path, a.argv())
				}
			})
		}
	}
}
