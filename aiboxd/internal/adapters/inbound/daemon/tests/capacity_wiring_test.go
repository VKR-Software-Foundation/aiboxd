package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"aiboxd/internal/domain/sandbox"

	"encoding/json"
	"net/http"
	"testing"
)

// TestCapacityReachesTheHTTPHandlerFromParsedOptions is the WIRING assertion: the
// number the operator typed is the number the handler enforces.
//
// It goes through the same conversion the composition root uses (capacityOf ->
// Deps.Capacity) rather than setting Deps.Capacity by hand, because the defect this
// guards against is a wiring point that hard-codes a zero. A test that set the field
// directly would pass against exactly that bug.
//
// MUTATION: hard-code Capacity: 0 at the wiring point -> red, the second create is
// admitted and answers 200.
func TestCapacityReachesTheHTTPHandlerFromParsedOptions(t *testing.T) {
	h := newHarness(t)
	h.capSandboxes(t, 1)

	resp := h.do(t, http.MethodPost, "/v3/sandboxes", []byte(plainCreateBody))
	if resp.Code != http.StatusOK {
		t.Fatalf("first create answered %d, want 200: %s", resp.Code, resp.Body.String())
	}
	rec := h.do(t, http.MethodPost, "/v3/sandboxes", []byte(plainCreateBody))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("second create answered %d, want 503: %s. The handler is enforcing no "+
			"capacity, which is what a wiring point that passes the zero value looks like",
			rec.Code, rec.Body.String())
	}
	var body httpx.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Err.Code != httpx.CodeSandboxCapacityExhausted {
		t.Errorf("error.code = %q, want %q", body.Err.Code, httpx.CodeSandboxCapacityExhausted)
	}
}

// TestCapacityZeroStillAdmitsEverythingOverHTTP: the unconfigured default must not
// refuse. This is the live box's behaviour and the reason the change is inert.
func TestCapacityZeroStillAdmitsEverythingOverHTTP(t *testing.T) {
	h := newHarness(t)
	h.capSandboxes(t, 0)
	for i := 1; i <= 3; i++ {
		resp := h.do(t, http.MethodPost, "/v3/sandboxes", []byte(plainCreateBody))
		if resp.Code != http.StatusOK {
			t.Fatalf("create #%d with no capacity configured answered %d: %s",
				i, resp.Code, resp.Body.String())
		}
	}
	_ = sandbox.NewRepo // the repo is the counter; keep the import honest
}
