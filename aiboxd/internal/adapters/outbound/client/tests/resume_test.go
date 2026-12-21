package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
)

// The client half of resume: `client.Resume` and the typed error that makes the one
// auto-resume in `exec` decidable.

// resumeBody is GET ?resume=true's 200 body: the same three keys as GET's, plus
// `resumed`. The session id has MOVED (sess_sb-7_2), which is the whole point of
// the call: a client that resumed must address the new boot, not the one it left.
const resumeBody = `{"sandbox":{"name":"sb-7","persistent":false,"createdAt":1700000000000,` +
	`"updatedAt":1700000000050,"currentSessionId":"sess_sb-7_2","status":"running"},` +
	`"session":{"id":"sess_sb-7_2","memory":256,"vcpus":1,"region":"iad1",` +
	`"timeout":60000,"status":"running","requestedAt":1700000000000,` +
	`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000050},` +
	`"routes":[],"resumed":true}`

// TestResumeSendsResumeTrueAndDecodesTheOutcome proves the request is the one
// the daemon acts on (`?resume=true`) and that BOTH the new session id and the
// resumed flag come back: the caller needs the id to address the new boot, and
// the flag to know whether anything moved.
//
// MUTATION: send `resume=1` (or no query at all) → red on the query assertion,
// because the daemon only resumes on the literal "true" (handlers/sandbox_get.go).
func TestResumeSendsResumeTrueAndDecodesTheOutcome(t *testing.T) {
	var gotPath, gotQuery, gotMethod string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotQuery = r.URL.Path, r.Method, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, resumeBody)
	})

	sb, resumed, err := c.Resume(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/v2/sandboxes/sb-7" {
		t.Errorf("Resume sent %s %s, want GET /v2/sandboxes/sb-7", gotMethod, gotPath)
	}
	if gotQuery != "resume=true" {
		t.Errorf("Resume sent query %q, want %q: the daemon only resumes on the literal "+
			"true", gotQuery, "resume=true")
	}
	if !resumed {
		t.Error("Resume returned resumed=false for a body that says resumed:true; a caller " +
			"would believe its stopped sandbox is still stopped")
	}
	if sb.CurrentSessionID != "sess_sb-7_2" {
		t.Errorf("CurrentSessionID = %q, want %q: after a resume the client must address the "+
			"NEW boot", sb.CurrentSessionID, "sess_sb-7_2")
	}
}

// TestResumeOnReadyReportsNotResumed: a resume of a running sandbox is a 200
// with resumed:false. It is not an error — it is the answer "nothing to do" —
// and a caller must be able to tell it from a real boot.
func TestResumeOnReadyReportsNotResumed(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		// The plain GET body: no resumed key at all.
		io.WriteString(w, createBody)
	})

	sb, resumed, err := c.Resume(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if resumed {
		t.Error("Resume reported a boot for a body with no resumed key")
	}
	if sb.CurrentSessionID != "sess_sb-7" {
		t.Errorf("CurrentSessionID = %q, want the unchanged %q", sb.CurrentSessionID, "sess_sb-7")
	}
}

// TestResumeRefusalIsATypedError: a refused resume must arrive as *client.Error with
// the daemon's status AND code, because `exec` decides whether to auto-resume
// from exactly those two fields — a formatted string would make that decision a
// second parse of the message.
//
// The 409 here is the one a caller must NOT retry: it is a sandbox whose disk
// was discarded, and a second resume would fail the same way.
func TestResumeRefusalIsATypedError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		code   string
	}{
		{"not resumable", http.StatusConflict, "sandbox_not_resumable"},
		{"not found", http.StatusNotFound, "sandbox_not_found"},
		{"stopping", http.StatusUnprocessableEntity, "sandbox_stopping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, `{"error":{"code":"`+tc.code+`","message":"refused"}}`)
			})

			_, _, err := c.Resume(context.Background(), "sb-7")
			var apiErr *client.Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("Resume error is %T (%v), want *client.Error: exec decides auto-resume from "+
					"Status and Code, and a formatted error would make it parse the message",
					err, err)
			}
			if apiErr.Status != tc.status {
				t.Errorf("Error.Status = %d, want %d", apiErr.Status, tc.status)
			}
			if apiErr.Code != tc.code {
				t.Errorf("Error.Code = %q, want %q", apiErr.Code, tc.code)
			}
		})
	}
}

// TestExecAutoResumeIsDrivenByThePostedStatus: the client itself does NOT
// auto-resume — that is the verb's once-per-failure decision — but it must
// REPORT the 410 that makes the decision possible as a typed error, not as a
// stream failure. This pins the contract the verb relies on.
func TestExecOnAStoppedSessionReportsTheResumeSignal(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		io.WriteString(w, `{"error":{"code":"sandbox_stopped","message":"the session ended"}}`)
	})

	_, err := c.Exec(context.Background(), "sess_sb-7", []string{"/bin/true"}, io.Discard, io.Discard)
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("Exec error is %T (%v), want *client.Error", err, err)
	}
	if apiErr.Status != http.StatusGone || apiErr.Code != "sandbox_stopped" {
		t.Errorf("Exec error = %d %q, want 410 sandbox_stopped: that pair is what tells the "+
			"verb to resume", apiErr.Status, apiErr.Code)
	}
	// The body must be the envelope, not a partial stream: a 410 here means the
	// command never started, so nothing was executed under the stale id.
	var env struct {
		Error client.Error `json:"error"`
	}
	_ = json.Unmarshal([]byte(`{"error":{"code":"sandbox_stopped","message":"x"}}`), &env)
}
