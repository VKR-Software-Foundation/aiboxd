package tests

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/outbound/state"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// TestDeleteUnknownIs404: deleting a name that was never created is the named
// 404 the SDK's create-on-not-found path understands, not a 500 or a silent 200.
func TestDeleteUnknownIs404(t *testing.T) {
	h := newHarness(t)
	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/never-made", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE unknown: status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSandboxNotFound {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeSandboxNotFound)
	}
}

// TestDeleteIsIdempotentOrNotFound: a second delete of the same name finds no
// aggregate (it was removed by the first), so it answers the same named 404.
// What matters is that it never re-runs teardown or fails with a 500.
func TestDeleteIsIdempotentOrNotFound(t *testing.T) {
	h := newHarness(t)
	h.create(t, "gone")

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/gone?force=true", nil)
	wantStatus(t, rec, http.StatusOK)

	rec = h.do(t, http.MethodDelete, "/v2/sandboxes/gone", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("second DELETE: status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSandboxNotFound {
		t.Errorf("second DELETE error.code = %q, want %q", got, httpx.CodeSandboxNotFound)
	}
	if ids := h.repo.IDs(); len(ids) != 0 {
		t.Errorf("repo ids = %v after delete, want none", ids)
	}
}

// TestDeleteRunningSandboxRequiresForceOptIn: the running-sandbox refusal is
// enforced by the SERVER, not only the CLI: a DELETE of a running sandbox
// without force=true answers 409 and changes nothing, and the same request
// with force=true removes it.
func TestDeleteRunningSandboxRequiresForceOptIn(t *testing.T) {
	h := newHarness(t)
	h.create(t, "running-one")

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/running-one", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("DELETE running without force: status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != httpx.CodeSandboxRunning {
		t.Errorf("error.code = %q, want %q", got, httpx.CodeSandboxRunning)
	}
	rec = h.get(t, "/v2/sandboxes/running-one")
	wantStatus(t, rec, http.StatusOK)

	rec = h.do(t, http.MethodDelete, "/v2/sandboxes/running-one?force=true", nil)
	wantStatus(t, rec, http.StatusOK)
	rec = h.get(t, "/v2/sandboxes/running-one")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET after forced DELETE: status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
}

// TestDeleteResponseParsesAsUpdateSandboxResponse: the SDK's delete() still runs
// the response validator (UpdateSandboxResponse = {sandbox: Sandbox, routes?}),
// so the body must be the full sandbox object with every required field, a
// status from the SDK's enum (never "deleted"), and a non-empty currentSessionId.
// A 204 or empty body would throw in the client.
func TestDeleteResponseParsesAsUpdateSandboxResponse(t *testing.T) {
	h := newHarness(t)
	h.create(t, "parse-me")

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/parse-me?force=true", nil)
	wantStatus(t, rec, http.StatusOK)

	var body daemon.UpdateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("DELETE body %s does not parse as UpdateSandboxResponse: %v", rec.Body.String(), err)
	}
	sb := body.Sandbox
	if sb.Name != "parse-me" {
		t.Errorf("sandbox.name = %q, want %q", sb.Name, "parse-me")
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
	if sb.Status == "deleted" {
		t.Error("sandbox.status = \"deleted\": the SDK's enum has no such value")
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
}

// TestDeleteRemovesTheViewFromTheStore: deleting a sandbox must remove its
// view rather than storing a stale one, so the view store neither gets nor
// enumerates the deleted sandbox afterwards.
func TestDeleteRemovesTheViewFromTheStore(t *testing.T) {
	h := newHarness(t)
	h.create(t, "viewed")
	if _, ok := h.srv.Views.Get("viewed"); !ok {
		t.Fatal("fixture: create did not record a view")
	}

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/viewed?force=true", nil)
	wantStatus(t, rec, http.StatusOK)

	if _, ok := h.srv.Views.Get("viewed"); ok {
		t.Error("view store still holds the deleted sandbox")
	}
	for _, v := range h.srv.Views.All() {
		if v.SandboxID == "viewed" {
			t.Errorf("view store still enumerates the deleted sandbox: %+v", v)
		}
	}
}

// TestDeleteRemovesFromPersistedManifest: the repo's delete must fire the
// persistence hook outside its lock so the on-disk sandbox manifest stops naming
// the removed aggregate. A restart after this delete must not restore it.
func TestDeleteRemovesFromPersistedManifest(t *testing.T) {
	h := newHarness(t)
	store := state.NewStore(filepath.Join(t.TempDir(), "state"))
	store.Wire(h.repo, snapshot.NewSnapshotRegistry())

	h.create(t, "persisted")
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load after create: %v", err)
	}
	if len(loaded.Sandboxes) != 1 || loaded.Sandboxes[0].ID != "persisted" {
		t.Fatalf("persisted sandboxes after create = %+v, want [persisted]", loaded.Sandboxes)
	}

	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/persisted?force=true", nil)
	wantStatus(t, rec, http.StatusOK)

	loaded, err = store.Load()
	if err != nil {
		t.Fatalf("Load after delete: %v", err)
	}
	if len(loaded.Sandboxes) != 0 {
		t.Fatalf("persisted sandboxes after delete = %+v, want none", loaded.Sandboxes)
	}
	if _, err := h.repo.Get("persisted"); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("repo.Get after delete = %v, want sandbox.ErrSandboxNotFound", err)
	}
}
