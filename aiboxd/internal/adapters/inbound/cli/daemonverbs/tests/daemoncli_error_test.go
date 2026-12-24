package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCLINeverPrintsRouterOrHTTPInternals pins the user-facing error contract:
// a transport/protocol-level failure — a router 404/405 envelope, or a
// non-envelope HTTP status the client could not parse — must be rendered as a
// clean sentence, never as `not_found: no route for GET ...` or `http_<status>`.
//
// MUTATION: print the raw *wireclient.Error → the banned substrings appear and
// this reds.
func TestCLINeverPrintsRouterOrHTTPInternals(t *testing.T) {
	envelope := func(status int, code, msg string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":"`+code+`","message":"`+msg+`"}}`)
		}
	}
	cases := []struct {
		name    string
		handler http.HandlerFunc
		banned  []string
	}{
		{
			name:    "router-level 404 envelope",
			handler: envelope(http.StatusNotFound, "not_found", "no route for GET /v2/sandboxes/sb-7"),
			banned:  []string{"no route for", "http_", "not_found", "GET /v2"},
		},
		{
			name:    "router-level 405 envelope",
			handler: envelope(http.StatusMethodNotAllowed, "method_not_allowed", "DELETE is not allowed on /v2/sandboxes/sb-7"),
			banned:  []string{"not allowed on", "http_", "method_not_allowed", "DELETE /v2"},
		},
		{
			name: "non-envelope 404",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "404 page not found", http.StatusNotFound)
			},
			banned: []string{"no route for", "http_", "404 page not found"},
		},
		{
			name: "non-envelope 500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "internal server error", http.StatusInternalServerError)
			},
			banned: []string{"no route for", "http_", "internal server error"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			code, stdout, stderr := runVerb(t, map[string]string{
				options.HTTPEnvName():      srv.URL,
				options.AuthTokenEnvName(): "tok",
			}, "get", "sb-7")
			if code != options.ExitFail {
				t.Fatalf("get exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
			}
			if stdout != "" {
				t.Errorf("a failed get printed %q on stdout", stdout)
			}
			for _, banned := range tc.banned {
				if strings.Contains(stderr, banned) {
					t.Errorf("stderr leaks %q: %q", banned, stderr)
				}
			}
			if !strings.Contains(stderr, "daemon rejected the request") {
				t.Errorf("stderr = %q, want the clean daemon-rejected sentence", stderr)
			}
		})
	}
}

// TestCLINamesDomainRefusals pins the other half of the same contract: a code
// the daemon's own handler chose is domain vocabulary, not plumbing, so it must
// reach the operator as `code: message` even when the code is one the router
// also uses (not_found, method_not_allowed) or one only the unbound fake routes
// emit (not_implemented). The message shape — not the bare code — is what says
// "router".
//
// MUTATION: classify on the code alone (the old switch) → every case here prints
// the generic sentence and this reds.
func TestCLINamesDomainRefusals(t *testing.T) {
	envelope := func(status int, code, msg string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":"`+code+`","message":"`+msg+`"}}`)
		}
	}
	cases := []struct {
		name    string
		code    string
		status  int
		message string
	}{
		{
			name:    "domain not_found",
			code:    "not_found",
			status:  http.StatusNotFound,
			message: "no sandbox with that id",
		},
		{
			name:    "domain not_implemented",
			code:    "not_implemented",
			status:  http.StatusNotImplemented,
			message: "fs write needs -backend=real",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(envelope(tc.status, tc.code, tc.message))
			defer srv.Close()

			code, _, stderr := runVerb(t, map[string]string{
				options.HTTPEnvName():      srv.URL,
				options.AuthTokenEnvName(): "tok",
			}, "get", "sb-7")
			if code != options.ExitFail {
				t.Fatalf("get exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
			}
			for _, want := range []string{tc.code, tc.message} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want %q preserved", stderr, want)
				}
			}
			if strings.Contains(stderr, "daemon rejected the request") {
				t.Errorf("stderr = %q, flattened a domain code into the generic sentence", stderr)
			}
		})
	}
}

// TestUnauthorizedKeepsCodeAndHint guards the other side of the translation:
// stable daemon codes the CLI branches on (here unauthorized) must survive as
// the operator-facing code, with the credential chain hint intact.
func TestUnauthorizedKeepsCodeAndHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthorized","message":"bad token"}}`)
	}))
	defer srv.Close()

	code, _, stderr := runVerb(t, map[string]string{
		options.HTTPEnvName():      srv.URL,
		options.AuthTokenEnvName(): "wrong",
	}, "list")
	if code != options.ExitFail {
		t.Fatalf("list with a rejected token exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
	}
	for _, want := range []string{"unauthorized", "-auth-token", options.AuthTokenEnvName(), "Compare against that file"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr = %q, want %q preserved", stderr, want)
		}
	}
}
