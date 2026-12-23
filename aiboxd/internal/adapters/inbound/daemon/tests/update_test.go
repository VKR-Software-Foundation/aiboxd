package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
)

// PATCH /v2/sandboxes/{name} is the route Sandbox.update() drives
// (sandbox.js:1120-1159, api-client.js:633-656). The SDK sends only the keys
// the caller passed (JSON.stringify drops undefined) and replaces its whole
// sandbox handle with response.json.sandbox, so the answer must be the full
// sandbox object and every field the daemon cannot honour must be refused by
// name rather than silently dropped.

func patchSandbox(t *testing.T, h *harness, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	return h.do(t, http.MethodPatch, "/v2/sandboxes/"+name, []byte(body))
}

// TestUpdateRejectsResourceMutation: sizing is fixed at create time. The SDK
// derives memory from vcpus (sandbox.js:1124-1127), which is not this daemon's
// pairing, and the aggregate keeps both values unexported with no setters — so
// a resize is refused outright and the sandbox read back afterwards is
// unchanged.
func TestUpdateRejectsResourceMutation(t *testing.T) {
	h := newHarness(t)
	h.create(t, "resize-me")
	before := h.get(t, "/v2/sandboxes/resize-me")
	wantStatus(t, before, http.StatusOK)

	rec := patchSandbox(t, h, "resize-me", `{"resources":{"vcpus":4,"memory":8192}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeUnsupportedParameter {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeUnsupportedParameter)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "resources") {
		t.Errorf("error.message = %q, want it to name resources", msg)
	}

	after := h.get(t, "/v2/sandboxes/resize-me")
	wantStatus(t, after, http.StatusOK)
	if before.Body.String() != after.Body.String() {
		t.Errorf("GET changed after a refused resize:\nbefore: %s\nafter:  %s", before.Body.String(), after.Body.String())
	}
}

// TestUpdateRejectsResourceMutationMemory: memory alone is a resource mutation
// too — the SDK's own pairing is not the only way a caller can ask.
func TestUpdateRejectsResourceMutationMemory(t *testing.T) {
	h := newHarness(t)
	h.create(t, "resize-mem")
	before := h.get(t, "/v2/sandboxes/resize-mem")
	wantStatus(t, before, http.StatusOK)

	rec := patchSandbox(t, h, "resize-mem", `{"resources":{"memory":4096}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeUnsupportedParameter {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeUnsupportedParameter)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "resources") {
		t.Errorf("error.message = %q, want it to name resources", msg)
	}

	after := h.get(t, "/v2/sandboxes/resize-mem")
	wantStatus(t, after, http.StatusOK)
	if before.Body.String() != after.Body.String() {
		t.Errorf("GET changed after a refused memory mutation:\nbefore: %s\nafter:  %s", before.Body.String(), after.Body.String())
	}
}

// TestUpdateUnknownSandboxIs404: updating a name that was never created is the
// named 404 sandbox_not_found, not a 500 or a silent 200.
func TestUpdateUnknownSandboxIs404(t *testing.T) {
	h := newHarness(t)
	rec := patchSandbox(t, h, "never-made", `{}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSandboxNotFound {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeSandboxNotFound)
	}
}

// TestUpdateUnknownFieldIsRejected: the decoder is strict so a parameter this
// daemon has not decided about fails loudly at the call instead of being
// silently dropped.
func TestUpdateUnknownFieldIsRejected(t *testing.T) {
	h := newHarness(t)
	h.create(t, "unknown-field")
	before := h.get(t, "/v2/sandboxes/unknown-field")
	wantStatus(t, before, http.StatusOK)

	rec := patchSandbox(t, h, "unknown-field", `{"notAField":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeBadRequest {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeBadRequest)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "notAField") {
		t.Errorf("error.message = %q, want it to name notAField", msg)
	}

	after := h.get(t, "/v2/sandboxes/unknown-field")
	wantStatus(t, after, http.StatusOK)
	if before.Body.String() != after.Body.String() {
		t.Errorf("GET changed after a rejected unknown field:\nbefore: %s\nafter:  %s", before.Body.String(), after.Body.String())
	}
}

// TestUpdateResponseCarriesTheFullSandbox: update() replaces its sandbox
// handle with response.json.sandbox (sandbox.js:1157), and the SDK validates
// UpdateSandboxResponse = {sandbox: Sandbox, routes?}. The required fields must
// be present and must describe the sandbox GET returns.
func TestUpdateResponseCarriesTheFullSandbox(t *testing.T) {
	h := newHarness(t)
	h.create(t, "full-sandbox")

	rec := patchSandbox(t, h, "full-sandbox", `{}`)
	wantStatus(t, rec, http.StatusOK)

	var body daemon.UpdateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s does not parse as UpdateSandboxResponse: %v", rec.Body.String(), err)
	}
	sb := body.Sandbox
	if sb.Name != "full-sandbox" {
		t.Errorf("sandbox.name = %q, want full-sandbox", sb.Name)
	}
	if sb.Persistent {
		t.Error("sandbox.persistent = true, want false")
	}
	if sb.CreatedAt == 0 || sb.UpdatedAt == 0 {
		t.Errorf("sandbox timestamps = (%d, %d), want both non-zero", sb.CreatedAt, sb.UpdatedAt)
	}
	if sb.CurrentSessionID == "" {
		t.Error("sandbox.currentSessionId is empty; the SDK validator requires a string")
	}
	validStatuses := map[string]bool{
		"pending": true, "running": true, "stopping": true, "stopped": true,
		"failed": true, "aborted": true, "snapshotting": true,
	}
	if !validStatuses[sb.Status] {
		t.Errorf("sandbox.status = %q, want one of the SDK's seven values", sb.Status)
	}

	// The required keys must be PRESENT in the raw JSON, not merely zero-valued
	// fields on the decoded struct.
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("raw body: %v", err)
	}
	sandboxRaw, ok := raw["sandbox"]
	if !ok {
		t.Fatalf("body %s has no top-level sandbox object", rec.Body.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(sandboxRaw, &fields); err != nil {
		t.Fatalf("sandbox object: %v", err)
	}
	for _, key := range []string{"name", "persistent", "createdAt", "updatedAt", "currentSessionId", "status"} {
		if _, present := fields[key]; !present {
			t.Errorf("sandbox is missing required key %q in %s", key, rec.Body.String())
		}
	}

	// The sandbox half must be the same object a plain GET answers with.
	getRec := h.get(t, "/v2/sandboxes/full-sandbox")
	wantStatus(t, getRec, http.StatusOK)
	var getRaw map[string]json.RawMessage
	if err := json.Unmarshal(getRec.Body.Bytes(), &getRaw); err != nil {
		t.Fatalf("GET raw body: %v", err)
	}
	if string(sandboxRaw) != string(getRaw["sandbox"]) {
		t.Errorf("PATCH sandbox = %s, GET sandbox = %s; they must agree", sandboxRaw, getRaw["sandbox"])
	}
}

// TestUpdateAcceptsPersistentFalse: explicit false is the SDK's default and
// agrees with what this daemon actually provides (persistent is always false),
// so it is accepted as a no-op. No field can change the sandbox's persistent
// value; true is refused below.
func TestUpdateAcceptsPersistentFalse(t *testing.T) {
	h := newHarness(t)
	h.create(t, "keep-false")
	before := h.get(t, "/v2/sandboxes/keep-false")
	wantStatus(t, before, http.StatusOK)

	rec := patchSandbox(t, h, "keep-false", `{"persistent":false}`)
	wantStatus(t, rec, http.StatusOK)

	var body daemon.UpdateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal update response: %v", err)
	}
	if body.Sandbox.Persistent {
		t.Error("sandbox.persistent = true, want false")
	}

	after := h.get(t, "/v2/sandboxes/keep-false")
	wantStatus(t, after, http.StatusOK)
	if before.Body.String() != after.Body.String() {
		t.Errorf("persistent:false changed the sandbox:\nbefore: %s\nafter:  %s", before.Body.String(), after.Body.String())
	}
}

// assertUpdateRefused pins the refusal contract for one unsupported field:
// 400 unsupported_parameter, a message naming the field, and a GET that is
// byte-identical before and after.
func assertUpdateRefused(t *testing.T, body, field string) {
	t.Helper()
	h := newHarness(t)
	h.create(t, "refuse-me")
	before := h.get(t, "/v2/sandboxes/refuse-me")
	wantStatus(t, before, http.StatusOK)

	rec := patchSandbox(t, h, "refuse-me", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeUnsupportedParameter {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeUnsupportedParameter)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, field) {
		t.Errorf("error.message = %q, want it to name %s", msg, field)
	}

	after := h.get(t, "/v2/sandboxes/refuse-me")
	wantStatus(t, after, http.StatusOK)
	if before.Body.String() != after.Body.String() {
		t.Errorf("GET changed after a refused %s:\nbefore: %s\nafter:  %s", field, before.Body.String(), after.Body.String())
	}
}

func TestUpdateRejectsPersistentTrue(t *testing.T) {
	assertUpdateRefused(t, `{"persistent":true}`, "persistent")
}

func TestUpdateRefusesTimeout(t *testing.T) {
	assertUpdateRefused(t, `{"timeout":120000}`, "timeout")
}

func TestUpdateRefusesNetworkPolicy(t *testing.T) {
	assertUpdateRefused(t, `{"networkPolicy":{"mode":"deny-all"}}`, "networkPolicy")
}

func TestUpdateRefusesNetworkID(t *testing.T) {
	assertUpdateRefused(t, `{"networkId":"net_123"}`, "networkId")
}

func TestUpdateRefusesTags(t *testing.T) {
	assertUpdateRefused(t, `{"tags":{"env":"prod"}}`, "tags")
}

func TestUpdateRefusesPorts(t *testing.T) {
	assertUpdateRefused(t, `{"ports":[3000]}`, "ports")
}

func TestUpdateRefusesSnapshotExpiration(t *testing.T) {
	assertUpdateRefused(t, `{"snapshotExpiration":86400000}`, "snapshotExpiration")
}

func TestUpdateRefusesExpiryNotificationLeadTime(t *testing.T) {
	assertUpdateRefused(t, `{"expiryNotificationLeadTime":3600000}`, "expiryNotificationLeadTime")
}

func TestUpdateRefusesKeepLastSnapshots(t *testing.T) {
	assertUpdateRefused(t, `{"keepLastSnapshots":3}`, "keepLastSnapshots")
}

func TestUpdateRefusesCurrentSnapshotID(t *testing.T) {
	assertUpdateRefused(t, `{"currentSnapshotId":"snap_1"}`, "currentSnapshotId")
}

func TestUpdateRefusesRegion(t *testing.T) {
	assertUpdateRefused(t, `{"region":"sfo1"}`, "region")
}

func TestUpdateRefusesFailoverRegions(t *testing.T) {
	assertUpdateRefused(t, `{"failoverRegions":["sfo1"]}`, "failoverRegions")
}

func TestUpdateRefusesMounts(t *testing.T) {
	assertUpdateRefused(t, `{"mounts":[]}`, "mounts")
}

// TestUpdateStoppedSandboxFollowsTheStateTable: update is a sandbox-scoped
// route, and the state decision is the ONE table in sandbox.AssessRecord
// (shared.RefuseSession): a preserved stop answers 410 sandbox_stopped.
func TestUpdateStoppedSandboxFollowsTheStateTable(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "stopped-update")
	h.stopSession(t, created.Session.ID)

	rec := patchSandbox(t, h, "stopped-update", `{}`)
	if rec.Code != http.StatusGone {
		t.Fatalf("status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeSandboxStopped)
	}
}

// TestUpdateFailedSandboxFollowsTheStateTable: a failed sandbox is
// ErrSandboxNotResumable in AssessRecord, which is 409 sandbox_not_resumable.
func TestUpdateFailedSandboxFollowsTheStateTable(t *testing.T) {
	h := newHarness(t)
	parkedSandbox(t, h, "failed-update", sandbox.StateFailed)

	rec := patchSandbox(t, h, "failed-update", `{}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSandboxNotResumable {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeSandboxNotResumable)
	}
}

// TestUpdateSessionExtendTimeoutRefused: Sandbox.update({timeout}) fires
// POST .../sessions/{id}/extend-timeout BEFORE the PATCH when the session is
// running (sandbox.js:1128-1135). This daemon has no session deadline to
// extend, so the route exists to answer a typed unsupported_parameter refusal
// instead of a generic 404 the SDK reports as "not found".
func TestUpdateSessionExtendTimeoutRefused(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "extend-timeout")
	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/extend-timeout", []byte(`{"duration":1000}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeUnsupportedParameter {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeUnsupportedParameter)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "extend-timeout") && !strings.Contains(msg, "timeout") {
		t.Errorf("error.message = %q, want it to name the timeout extension", msg)
	}
}

// TestUpdateSessionNetworkPolicyRefused: Sandbox.update({networkPolicy}) fires
// POST .../sessions/{id}/network-policy BEFORE the PATCH when the session is
// live (sandbox.js:1136). Sandboxes have no network policy in this daemon, so
// the route answers a typed unsupported_parameter refusal.
func TestUpdateSessionNetworkPolicyRefused(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "network-policy")
	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/network-policy", []byte(`{"mode":"deny-all"}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeUnsupportedParameter {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeUnsupportedParameter)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "network-policy") && !strings.Contains(msg, "network policy") {
		t.Errorf("error.message = %q, want it to name the network policy", msg)
	}
}
