package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestUnnamedCreateFailureNamesTheMintedID is the diagnosability contract for an
// unnamed create that fails.
//
// The handler captured `name := req.Name` BEFORE the use case ran, so for an
// unnamed create that value is "", and the error was rendered as
// `create sandbox ""` — a message that names no sandbox at all, which is exactly
// the sandbox the operator needs in order to find the failure in the log. The
// use case already returns the Failed aggregate carrying the id it minted
// (create.go fail()), so the id is available; only the handler's use of it was
// wrong.
//
// The failure chosen is a failed attach: it happens AFTER the id was minted, so
// the create is genuinely the one that would have been reported.
//
// Mutation that reddens it: passing the captured `name` to createError instead
// of the failed sandbox's id. The message then reads `create sandbox ""` and no
// sb-N appears.
func TestUnnamedCreateFailureNamesTheMintedID(t *testing.T) {
	h := newHarness(t)
	h.attachFails(errors.New("network: create network namespace: File exists"))

	// No name: the id is the generator's, sb-1.
	oc := reqBody{ProjectID: "prj_x", Image: "vercel/sandbox/universal:latest"}
	rec := h.post(t, "/v3/sandboxes", oc.raw(t))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}

	var body struct {
		Error httpx.ErrorBody `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Error.Code != httpx.CodeInternal {
		t.Fatalf("error.code = %q, want %q", body.Error.Code, httpx.CodeInternal)
	}
	if !strings.Contains(body.Error.Message, `"sb-1"`) {
		t.Fatalf("message %q does not name the sandbox the create actually tried to make "+
			"(the minted id sb-1); an empty name tells the operator nothing", body.Error.Message)
	}
	if strings.Contains(body.Error.Message, `""`) {
		t.Fatalf("message %q still renders an empty sandbox name", body.Error.Message)
	}
}

// TestNamedCreateFailureStillNamesTheRequestName keeps the named path unchanged:
// a create for a client-supplied name reports that name, and the same id is what
// the use case used.
//
// Mutation that reddens it: always using the failed sandbox's id, which for a
// named create happens to agree here — so the test instead pins the AGREEMENT,
// and reddens if the two ever diverge (e.g. if a named create stopped using the
// name as its id, the message would name a sandbox the client never asked for).
func TestNamedCreateFailureStillNamesTheRequestName(t *testing.T) {
	h := newHarness(t)
	h.attachFails(errors.New("network: create network namespace: Operation not permitted"))

	named := reqBody{ProjectID: "prj_x", Image: "vercel/sandbox/universal:latest", Name: "chosen"}
	rec := h.post(t, "/v3/sandboxes", named.raw(t))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Error httpx.ErrorBody `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !strings.Contains(body.Error.Message, `"chosen"`) {
		t.Fatalf("message %q does not name the client-supplied name %q", body.Error.Message, "chosen")
	}
}
