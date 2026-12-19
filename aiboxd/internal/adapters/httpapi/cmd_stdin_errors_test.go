package httpapi

import (
	"net/http"
	"testing"
)

// TestCommandStdinUnavailableIs400 pins the pair the SDK matches.
//
// pipe-stdin.js:93-97 is the authority:
//
//	function isInputNoLongerAccepted(error) {
//	  ...
//	  return error.response.status === 404
//	      || error.response.status === 400 && code === "command_stdin_unavailable";
//	}
//
// So the predicate is exactly (400, "command_stdin_unavailable"). A 409 or a 422
// carrying the same code would NOT stop the SDK's pipe, and a 400 with a
// different code would not either — the client would keep writing to a dead
// stdin. This test is the one place that pair is asserted, because the handler
// delegates the status to statusForCode rather than choosing it.
func TestCommandStdinUnavailableIs400(t *testing.T) {
	if got := statusForCode(CodeCommandStdinUnavailable); got != http.StatusBadRequest {
		t.Fatalf("statusForCode(%q) = %d, want 400: pipe-stdin.js:93-97 matches "+
			"`status === 400 && code === \"command_stdin_unavailable\"` and nothing else",
			CodeCommandStdinUnavailable, got)
	}
	if CodeCommandStdinUnavailable != "command_stdin_unavailable" {
		t.Fatalf("CodeCommandStdinUnavailable = %q, want the exact string pipe-stdin.js:96 compares",
			CodeCommandStdinUnavailable)
	}
}

// TestCommandStdinUnavailableIsNotAResumeCode: it is a terminal answer, not a
// retry signal. Sandbox.withResume retries 410 and the two 422 codes
// (sandbox.js:35-49); this code must be none of them, and it must not acquire
// one of those statuses either.
func TestCommandStdinUnavailableIsNotAResumeCode(t *testing.T) {
	if resumeSignalCodes[CodeCommandStdinUnavailable] {
		t.Fatalf("%q is one of the SDK's resume codes (sandbox.js:35-49)", CodeCommandStdinUnavailable)
	}
	switch got := statusForCode(CodeCommandStdinUnavailable); got {
	case http.StatusGone, http.StatusUnprocessableEntity:
		t.Fatalf("statusForCode(%q) = %d; 410 and 422 are the resume signals", CodeCommandStdinUnavailable, got)
	}
}

// TestCommandStdinUnavailableIsNotAConflict is the asymmetry the route relies
// on, stated once: a stopped sandbox on the COMMAND route is 409
// sandbox_stopped, but an unwritable PIPE is 400 command_stdin_unavailable. The
// two must not be merged, because the SDK branches on different things: the
// first is a state to recover from at the sandbox level, the second is "your
// stdin is gone, stop piping".
func TestCommandStdinUnavailableIsNotAConflict(t *testing.T) {
	if statusForCode(CodeCommandStdinUnavailable) == statusForCode(CodeSandboxStopped) {
		t.Fatal("command_stdin_unavailable and sandbox_stopped share a status; the SDK treats " +
			"them differently (pipe-stdin.js:93-97 vs sandbox.js:35-49)")
	}
	if CodeCommandStdinUnavailable == CodeCommandNotFound {
		t.Fatal("an unwritable pipe and an unknown command share a code; the first is 400 and " +
			"the second is 404 command_not_found")
	}
}
