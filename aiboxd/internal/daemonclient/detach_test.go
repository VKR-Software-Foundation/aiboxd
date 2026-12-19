package daemonclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestStartDetachedIsBoundedByTheClientTimeout is the anti-hang rule: starting a
// detached command is a small request/response, so a daemon that accepts the
// connection and never answers must fail the call rather than hang it forever.
//
// THE CALL USES context.Background() DELIBERATELY, the way the CLI does. A client
// that cleared its Timeout for every request would leave nothing bounding this
// one — the caller supplied no deadline, and the probe-level guard here is the
// only one there is.
//
// MUTATION: clear the client Timeout on this path (httpc.Timeout = 0) → red,
// because the call hangs until the test's own 5s context gives up instead of
// returning a timeout error at ~50ms.
func TestStartDetachedIsBoundedByTheClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Longer than the client's timeout, so the client must give up first. The
		// server stops early when the client hangs up, so the 2s is an upper
		// bound on the HANDLER's wait, not on the assertion: the test asserts on
		// how fast the CLIENT returns, below.
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)

	c := New(srv.URL, "test-token", srv.Client())
	c.timeout = 50 * time.Millisecond

	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := c.StartDetached(context.Background(), "sess_sb-7", []string{"/bin/sh"}, false)
		done <- err
	}()

	select {
	case err := <-done:
		// The CLIENT returned; the server's own wait is not what was measured.
		// Anything near the 2s handler wait means the call was not bounded.
		if el := time.Since(start); el > time.Second {
			t.Errorf("StartDetached took %s to give up on a stalled daemon with a 50ms "+
				"client timeout; the timeout is not applied to this path", el)
		}
		if err == nil {
			t.Fatal("a stalled daemon was reported as a started command")
		}
		if !errors.Is(err, context.DeadlineExceeded) && !isTimeout(err) {
			t.Errorf("StartDetached failed with %v, want a timeout: the call must be bounded "+
				"by the client timeout rather than wait for a daemon that never answers", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StartDetached hung: a plain request/response call with no caller deadline " +
			"must still be bounded by the client's own timeout")
	}
}

// isTimeout reports whether err is a net timeout, which is how http.Client
// surfaces its own Timeout firing (`net.Error.Timeout() == true`).
func isTimeout(err error) bool {
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) {
		return ne.Timeout()
	}
	return false
}

// This file pins StartDetached, the one method whose request body must OMIT the
// `wait` key. The route selects the detached form by the PRESENCE of that key,
// not its value (handlers_command.go:150 `if req.Wait == nil`), so a client that
// sent `wait:false` would receive a stream and a status that never terminates —
// the exact inversion of what `exec` needs. Asserting the key is ABSENT is
// therefore the assertion, not a stylistic detail.

// detachBody is the 200 body the detached form answers (handlers_command.go:152,
// CommandResponse): the command metadata with exitCode null, since nothing has
// run to completion yet (validators.js:146).
const detachBody = `{"command":{"id":"cmd_det_1","name":"/bin/sh","args":["-c","sleep 60"],` +
	`"cwd":"/vercel/sandbox","sessionId":"sess_sb-7","exitCode":null,"startedAt":1700000000000}}`

// TestStartDetachedOmitsWaitAndUnwrapsTheCommand is the whole contract in one
// test: the path, the ABSENT wait key, and the unwrap.
//
// MUTATION: set Wait to &false instead of nil → red, because the key is then
// present and the daemon streams instead of detaching. Decode the body flat
// without the command unwrap → red, because the ID is "".
func TestStartDetachedOmitsWaitAndUnwrapsTheCommand(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, detachBody)
	})

	cmd, err := c.StartDetached(context.Background(), "sess_sb-7",
		[]string{"/bin/sh", "-c", "sleep 60"}, false)
	if err != nil {
		t.Fatalf("StartDetached: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/cmd" {
		t.Errorf("StartDetached sent %s %s, want POST /v2/sandboxes/sessions/sess_sb-7/cmd",
			gotMethod, gotPath)
	}
	// THE KEY IS ABSENT, not false. Presence is what selects the waiting form
	// (handlers_command.go:150), so the value is irrelevant and only the absence
	// proves the client asked for the detached form.
	if _, present := gotBody["wait"]; present {
		t.Errorf("the detached request carries wait=%v; the route selects the detached "+
			"form by the ABSENCE of that key, so this request would stream instead of "+
			"detach", gotBody["wait"])
	}
	if gotBody["command"] != "/bin/sh" {
		t.Errorf("the detached request has command=%v, want /bin/sh", gotBody["command"])
	}
	args, ok := gotBody["args"].([]any)
	if !ok || len(args) != 2 || args[0] != "-c" || args[1] != "sleep 60" {
		t.Errorf("the detached request has args=%v, want [-c sleep 60]", gotBody["args"])
	}
	if cmd.ID != "cmd_det_1" {
		t.Errorf("StartDetached returned id %q, want cmd_det_1: the client unwraps the body's "+
			"command key", cmd.ID)
	}
	if cmd.SessionID != "sess_sb-7" {
		t.Errorf("StartDetached returned sessionId %q, want sess_sb-7", cmd.SessionID)
	}
	if cmd.ExitCode != nil {
		t.Errorf("StartDetached returned exitCode %v on a running command; it is null until "+
			"the command finishes", *cmd.ExitCode)
	}
	if cmd.StartedAt != 1700000000000 {
		t.Errorf("StartDetached returned startedAt %d, want 1700000000000", cmd.StartedAt)
	}
}

// TestStartDetachedAttachesStdinOnlyWhenAsked pins the one optional key. The
// server models attachStdin as a *bool (handlers_command.go:54), so it must be
// SENT only when a caller asked for it: an always-present `false` would be a
// second, noisier spelling of a request nobody made.
//
// MUTATION: send attachStdin unconditionally → red on the false case.
func TestStartDetachedAttachesStdinOnlyWhenAsked(t *testing.T) {
	for _, attach := range []bool{true, false} {
		var gotBody map[string]any
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			io.WriteString(w, detachBody)
		})

		if _, err := c.StartDetached(context.Background(), "sess_sb-7",
			[]string{"/bin/cat"}, attach); err != nil {
			t.Fatalf("StartDetached(attachStdin=%v): %v", attach, err)
		}
		got, present := gotBody["attachStdin"]
		if attach && !present {
			t.Errorf("attachStdin=true was not sent: %v", gotBody)
		}
		if !attach && present {
			t.Errorf("attachStdin=%v was sent though the caller asked for no stdin: %v",
				got, gotBody)
		}
	}
}

// TestStartDetachedSurfacesTheDaemonCode keeps the non-2xx rule: a refused start
// is a *Error carrying the daemon's code, and never a zero Command presented as a
// started one.
//
// MUTATION: return the zero Command with a nil error on a 4xx → red.
func TestStartDetachedSurfacesTheDaemonCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":{"code":"sandbox_stopped","message":"the sandbox is stopped"}}`)
	})

	cmd, err := c.StartDetached(context.Background(), "sess_sb-7", []string{"/bin/sh"}, false)
	if err == nil {
		t.Fatalf("a 409 was reported as a started command: %+v", cmd)
	}
	if cmd.ID != "" {
		t.Errorf("a refused StartDetached returned a command id %q", cmd.ID)
	}
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the error is %T (%v), not a *daemonclient.Error", err, err)
	}
	if apiErr.Code != "sandbox_stopped" {
		t.Errorf("Error.Code = %q, want sandbox_stopped", apiErr.Code)
	}
	if !strings.Contains(apiErr.Message, "stopped") {
		t.Errorf("Error.Message = %q; the daemon's message was dropped", apiErr.Message)
	}
}

// TestStartDetachedRefusesAnEmptyArgv is the same guard Exec keeps: there is no
// command to start, and posting one would let the server answer a 400 for an
// error this client can name.
//
// MUTATION: drop the guard → the request is sent → red on the sent-path assertion.
func TestStartDetachedRefusesAnEmptyArgv(t *testing.T) {
	var sent bool
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		sent = true
		io.WriteString(w, detachBody)
	})

	if _, err := c.StartDetached(context.Background(), "sess_sb-7", nil, false); err == nil {
		t.Fatal("StartDetached(nil argv) reported success")
	}
	if sent {
		t.Error("an empty argv still reached the daemon; the client should refuse it itself")
	}
}
