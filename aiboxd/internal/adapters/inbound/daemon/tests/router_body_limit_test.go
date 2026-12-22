package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// countingReader is a request body that records how many bytes were read from
// it. A transport-level cap must stop reading at the limit rather than buffer the
// whole body and then reject it, so the assertion is on BYTES READ, not on the
// response alone.
type countingReader struct {
	r    io.Reader
	read int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += int64(n)
	return n, err
}

// TestCreateBodyUnderTheCapIsAccepted pins the ordinary case: a body well under
// the per-request cap reaches the use case and creates the sandbox. Without this
// a cap could be set to zero and the over-cap test would still pass.
func TestCreateBodyUnderTheCapIsAccepted(t *testing.T) {
	h := newHarness(t)
	body := createBody("under")
	rec := httptest.NewRecorder()
	req := authed(httptest.NewRequest(http.MethodPost, "/v3/sandboxes", strings.NewReader(string(body))))

	h.srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a body under the cap; envelope %s", rec.Code, rec.Body.String())
	}
}

// TestCreateBodyOverTheCapIsRefusedWithoutBufferingAll pins the body bound.
//
// Before the bound, decodeJSON had no size limit, so a client could make the
// daemon buffer an arbitrarily large body to decode a struct that cannot hold
// it. The refusal must be the ordinary bad_request envelope (the same one fs
// routes produce through http.MaxBytesReader), and the cap must stop the read at
// the limit: reading the whole body first would keep the allocation the bound
// exists to prevent.
func TestCreateBodyOverTheCapIsRefusedWithoutBufferingAll(t *testing.T) {
	h := newHarness(t)

	// One byte over the cap, as valid JSON prefix + filler, so the refusal is
	// about size and not about malformed JSON.
	const max = 1 << 20
	over := max + 1
	payload := `{"projectId":"prj_x","image":"x"}` + strings.Repeat(" ", over)
	cr := &countingReader{r: strings.NewReader(payload)}

	rec := httptest.NewRecorder()
	req := authed(httptest.NewRequest(http.MethodPost, "/v3/sandboxes", cr))
	h.srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for an over-cap body; envelope %s", rec.Code, rec.Body.String())
	}
	var env httpx.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("body %s is not the error envelope: %v", rec.Body.String(), err)
	}
	if env.Err.Code != httpx.CodeBadRequest {
		t.Fatalf("error.code = %q, want %q", env.Err.Code, httpx.CodeBadRequest)
	}
	// The whole body must NOT have been consumed: a bound that reads everything
	// and then rejects does not bound memory.
	if got := cr.read; got >= int64(len(payload)) {
		t.Fatalf("the request body was read in full (%d of %d bytes) before the cap refused it; "+
			"the bound must stop the read at the limit, not buffer then reject", got, len(payload))
	}
}
