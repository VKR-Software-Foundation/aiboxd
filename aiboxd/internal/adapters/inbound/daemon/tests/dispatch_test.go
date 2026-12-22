package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// TestEveryErrorBodyHasCodeAndMessage walks every registered route with a
// request that triggers an error, and asserts the envelope on each. No handler
// may invent its own shape: every error leaves through writeError.
//
// A route whose handler SUCCEEDS on this request is not an error case and is
// skipped by that route only: GET /v2/sandboxes answers 200 with an empty list
// (capture.jsonl:26), which is a correct success, not a missing envelope.
func TestEveryErrorBodyHasCodeAndMessage(t *testing.T) {
	routes := newHarness(t).srv.Routes()
	if len(routes) == 0 {
		t.Fatal("route table is empty")
	}
	srv := newTestServer(t)
	// DisagreementError is the one error the dispatcher can be handed that is
	// not produced by a handler; it must render too.
	for _, rt := range srv.Routes() {
		rec := routeRequest(t, srv, rt.Method, rt.Pattern)
		if rec.Code < 400 {
			// Only the list route answers successfully to an empty request.
			if rt.Pattern != "/v2/sandboxes" {
				t.Errorf("%s %s: status = %d, want an error status", rt.Method, rt.Pattern, rec.Code)
			}
			continue
		}
		assertEnvelope(t, rt.Method+" "+rt.Pattern, rec)
		assertEnvelope(t, rt.Method+" "+rt.Pattern, renderDisagreement(t, rt.Method, rt.Pattern))
	}
}

// TestDecodeJSONRejectsUnknownFields: a body carrying a field we do not model is
// an error, not a silent drop. This is stricter than the real API; the reason
// is in decodeJSON's comment.
func TestDecodeJSONRejectsUnknownFields(t *testing.T) {
	type known struct {
		Path string `json:"path"`
	}

	var ok known
	if err := httpx.DecodeJSON(strings.NewReader(`{"path":"/tmp/x"}`), &ok); err != nil {
		t.Errorf("known field rejected: %v", err)
	}
	if ok.Path != "/tmp/x" {
		t.Errorf("path = %q, want /tmp/x", ok.Path)
	}

	err := httpx.DecodeJSON(strings.NewReader(`{"path":"/tmp/x","dropped":true}`), &known{})
	if err == nil {
		t.Fatal("unknown field accepted; a silently dropped parameter is the failure this guards")
	}
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) || apiErr.Err.Code != daemon.CodeBadRequest {
		t.Errorf("unknown-field error = %v, want a %s envelope", err, daemon.CodeBadRequest)
	}

	// An empty body is valid: POST .../stop sends content-length 0
	// (capture.jsonl:21), which must not become a 400.
	if err := httpx.DecodeJSON(strings.NewReader(""), &known{}); err != nil {
		t.Errorf("empty body rejected: %v", err)
	}

	// Two JSON values in one body is trailing data, not two requests.
	if err := httpx.DecodeJSON(strings.NewReader(`{"path":"/a"}{"path":"/b"}`), &known{}); err == nil {
		t.Error("trailing JSON value accepted")
	}
}
