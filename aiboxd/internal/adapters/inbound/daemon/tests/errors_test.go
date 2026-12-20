package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"

	"archive/tar"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// resumeSignalCodes is the SDK's control-signal set for a RESUME, i.e. what
// withResume treats as "the sandbox went away, boot it again" — plus the two
// 422 codes it retries on. It is the allowed 410/422 set: any other code on a
// 410/422 is a status the client cannot act on.
var resumeSignalCodes = map[string]bool{
	daemon.CodeSandboxStopped:      true,
	daemon.CodeSnapshotNotFound:    true,
	daemon.CodeSandboxStopping:     true,
	daemon.CodeSandboxSnapshotting: true,
}

// fsWriteTrigger is a minimal VALID gzipped tar, so an fs/write request reaches
// sessionLookup rather than answering 400 on the archive first.
func fsWriteTrigger(t *testing.T) []byte {
	t.Helper()
	return buildTarGz(t, []tarEntry{{name: "f.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")}})
}

// checkControlSignalScoped is the one-line form of the invariant: a 410 or a
// 422 must carry a code the SDK actually acts on, and a 409 must not carry one
// of the resume codes (which would mean a code is on the wrong status).
func checkControlSignalScoped(t *testing.T, where string, rec *httptest.ResponseRecorder) {
	t.Helper()
	switch rec.Code {
	case http.StatusGone, http.StatusUnprocessableEntity:
		var env daemon.APIError
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: %d body %s is not the error envelope: %v", where, rec.Code, rec.Body.String(), err)
		}
		if !resumeSignalCodes[env.Err.Code] {
			t.Fatalf("%s: %d carries code %q, which is not a resume signal (allowed: %v)",
				where, rec.Code, env.Err.Code, resumeSignalCodes)
		}
	}
	if rec.Code == http.StatusConflict {
		var env daemon.APIError
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err == nil && resumeSignalCodes[env.Err.Code] {
			t.Fatalf("%s: 409 carries resume code %q; resume signals belong on 410/422", where, env.Err.Code)
		}
	}
}

// TestResumeRouteEmitsNoGone is the resume route's half of the invariant,
// asserted as a TABLE rather than left to the walk above: the route that IS the
// resume must never answer 410, whatever the sandbox's state.
//
// This is stated separately because it is the one rule withResume depends on and
// a misplaced sentinel mapping — sandbox.ErrSandboxNotResumable on daemon.CodeSandboxStopped
// — would still satisfy "410 carries a resume code" in the walk while making
// every refused resume retry forever.
func TestResumeRouteEmitsNoGone(t *testing.T) {
	states := []sandbox.State{
		sandbox.StatePending, sandbox.StateBooting, sandbox.StateReady,
		sandbox.StateStopping, sandbox.StateStopped, sandbox.StateFailed,
		sandbox.StateSnapshotting,
	}
	for _, st := range states {
		t.Run(st.String(), func(t *testing.T) {
			h := newHarness(t)
			name := "probe"
			if st == sandbox.StateStopped {
				// The one state a real create/stop can leave behind.
				h.servedThenStopped(t, name)
			} else {
				parkedSandbox(t, h, name, st)
			}
			rec := h.get(t, "/v2/sandboxes/"+name+"?resume=true")
			if rec.Code == http.StatusGone {
				t.Fatalf("%v: ?resume=true answered 410; withResume would retry its own answer", st)
			}
		})
	}
}

// TestAppSentinelsExist keeps the mapping and the sentinels in step: each app
// sentinel the adapter maps must exist and wrap nothing by accident, so a
// handler can errors.Is against it.
func TestAppSentinelsExist(t *testing.T) {
	for _, err := range []error{
		sandbox.ErrSandboxStopping,
		sandbox.ErrSandboxSnapshotting,
		sandbox.ErrSandboxNotResumable,
		snapshot.ErrSnapshotNotFound,
		sandbox.ErrSandboxExists,
	} {
		if err == nil {
			t.Errorf("a resume sentinel is nil")
			continue
		}
		if errors.Unwrap(err) != nil {
			t.Errorf("%v wraps another error; a sentinel must be a leaf", err)
		}
	}
}
