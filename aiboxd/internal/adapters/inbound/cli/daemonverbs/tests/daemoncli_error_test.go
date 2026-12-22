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
// a transport/protocol-level failure — a router 404 envelope, or a non-envelope
// HTTP status the client could not parse — must be rendered as a clean sentence,
// never as `not_found: no route for GET ...` or `http_<status>`.
//
// MUTATION: print the raw *wireclient.Error → the banned substrings appear and
// this reds.
func TestCLINeverPrintsRouterOrHTTPInternals(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "router-level 404 envelope",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":{"code":"not_found","message":"no route for GET /v2/sandboxes/sb-7"}}`)
			},
		},
		{
			name: "non-envelope 404",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "404 page not found", http.StatusNotFound)
			},
		},
		{
			name: "non-envelope 500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "internal server error", http.StatusInternalServerError)
			},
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
			for _, banned := range []string{"no route for", "http_", "not_found", "GET /v2"} {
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
