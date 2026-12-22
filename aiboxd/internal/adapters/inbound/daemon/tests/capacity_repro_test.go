package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// TestReproduction503Transcript is a TRANSCRIPT test: it runs the exact sequence an
// operator would to answer "what does the wire say when the box is full", and prints
// the observed status line and body so the answer is in the test log rather than in a
// claimed summary. Run it with -v to see the reproduction:
//
//	go test -count=1 -run TestReproduction503Transcript -v ./internal/adapters/inbound/daemon/tests/
//
// It asserts the same contract as TestCreatePastCapacityIs503SandboxCapacityExhausted
// and exists separately only so the transcript is visible; a regression reddens both.
func TestReproduction503Transcript(t *testing.T) {
	h := newHarness(t)
	h.capSandboxes(t, 1)

	for i, label := range []string{"POST #1 (fills the limit)", "POST #2 (past the limit)"} {
		resp := h.do(t, http.MethodPost, "/v3/sandboxes", []byte(plainCreateBody))
		t.Logf("%s -> HTTP %d\n%s", label, resp.Code, resp.Body.String())
		switch i {
		case 0:
			if resp.Code != http.StatusOK {
				t.Fatalf("the first create must succeed, got %d", resp.Code)
			}
		case 1:
			if resp.Code != http.StatusServiceUnavailable {
				t.Fatalf("the create past capacity must be 503, got %d", resp.Code)
			}
			var body httpx.APIError
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			fmt.Printf("transcript: HTTP %d %s\n", resp.Code, resp.Body.String())
			if body.Err.Code != httpx.CodeSandboxCapacityExhausted {
				t.Fatalf("code = %q", body.Err.Code)
			}
		}
	}
}
