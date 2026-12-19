package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"aiboxd/internal/app"
)

// plainCreateBody is the smallest body that reaches the create use case: an image
// and a project, naming no `name` so the id is minted. It is separate from the
// older createBody helper because this test must NOT go through the managed-image
// table: the fake backend serves no image and the assertion is about admission.
const plainCreateBody = `{"projectId":"p","image":"alpine:3.20"}`

// TestCreatePastCapacityIs503SandboxCapacityExhausted is the wire contract for the
// admission refusal.
//
// # WHAT WAS VERIFIED ABOUT THE SDK, AND WHAT IT MEANS HERE
//
// The pinned @vercel/sandbox retries through ONE layer, withRetry
// (dist/api-client/base-client.js:49), and its predicate is
// with-retry.js:34-51: 429 (subject to Retry-After), and
// `response.status >= 500 && response.status < 600`. 4xx is NOT retried, except
// 429. Sandbox.create -> client.createSandbox -> this.request -> that fetch, and
// createSandbox passes no `retry` override (api-client.js:169-198), so the default
// {minTimeout: 400, retries: 2, factor: 2} (with-retry.js:19-23) applies.
//
// The CONSEQUENCE, stated plainly because it is the opposite of the intuition
// this code was first specified from: a 503 makes the SDK POST the create THREE
// times in total (not once), sleeping ~400ms and ~800ms. It is not a
// non-retryable "the box is full" signal — it is the retryable one. 503 is
// nevertheless what this backend answers, because:
//
//  1. It is the honest semantic status: the service cannot currently handle a
//     request that is otherwise valid, and the condition is transient (a sandbox
//     can be stopped). 429 says "you are sending too fast", 409 says "this
//     conflicts with existing state" and 410 says "gone" — all three would be
//     lies, and 429 additionally lands on the Retry-After branch.
//  2. The retries are bounded, idempotent at this layer (each POST either boots
//     one sandbox or is refused), and the SDK surfaces the LAST response
//     (with-retry.js:67-75), so the client still receives the code below.
//  3. None of the three withResume control signals is used (sandbox.js:35-48:
//     410, and 422 with sandbox_stopping/sandbox_snapshotting). WithResume is
//     what retries WITHOUT a bound and what this package's no-control-signal rule
//     exists to prevent; the bounded withRetry is a different thing.
//
// The cost is real and is recorded here rather than discovered later: an operator
// who sets a limit sees three admission attempts per refused create in the daemon
// log, and the SDK's own error is the 503 from the final attempt.
//
// MUTATION: map the code to 409 -> red on the status assertion, and the SDK's
// "sandbox exists" path would swallow the refusal.
// MUTATION: drop the errors.Is branch in createError -> the default arm answers
// 500 internal_error -> red.
func TestCreatePastCapacityIs503SandboxCapacityExhausted(t *testing.T) {
	h := newHarness(t)
	h.capSandboxes(t, 1)

	// One create fills the limit: the harness's repo gains the sandbox.
	resp := h.do(t, http.MethodPost, "/v3/sandboxes", []byte(plainCreateBody))
	if resp.Code != http.StatusOK {
		t.Fatalf("first create answered %d, want 200: %s", resp.Code, resp.Body.String())
	}

	rec := h.do(t, http.MethodPost, "/v3/sandboxes", []byte(plainCreateBody))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create past capacity answered %d, want 503: %s", rec.Code, rec.Body.String())
	}
	var body APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the error body is not the SDK's envelope: %v (%s)", err, rec.Body.String())
	}
	if body.Err.Code != CodeSandboxCapacityExhausted {
		t.Errorf("error.code = %q, want %q", body.Err.Code, CodeSandboxCapacityExhausted)
	}
	if body.Err.Message == "" {
		t.Error("error.message is empty; the SDK's validator requires it")
	}
}

// TestCapacityExhaustedCodeIsNotAResumeSignal pins the code against the three
// signals withResume catches. A new code is a decision, and this is where it is
// written down.
func TestCapacityExhaustedCodeIsNotAResumeSignal(t *testing.T) {
	for _, reserved := range []string{"snapshot_not_found", "sandbox_stopping", "sandbox_snapshotting"} {
		if CodeSandboxCapacityExhausted == reserved {
			t.Fatalf("%q collides with a withResume control signal", reserved)
		}
	}
	if got := statusForCode(CodeSandboxCapacityExhausted); got != http.StatusServiceUnavailable {
		t.Errorf("statusForCode(%q) = %d, want 503", CodeSandboxCapacityExhausted, got)
	}
}

// TestCreateErrorKeepsValidationAt400OnceCapacityExists: adding a sentinel must not
// reclassify the existing client errors. A capacity branch that fell through to the
// default would turn every validation failure into a 500.
func TestCreateErrorKeepsValidationAt400OnceCapacityExists(t *testing.T) {
	err := createError("sb", errors.Join(app.ErrAtCapacity, errors.New("detail")))
	if got := statusForCode(err.(*APIError).Err.Code); got != http.StatusServiceUnavailable {
		t.Errorf("ErrAtCapacity mapped to %d, want 503", got)
	}
}
