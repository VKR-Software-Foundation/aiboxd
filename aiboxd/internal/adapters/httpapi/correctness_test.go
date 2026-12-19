package httpapi

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/domain"
)

// The wire half of the correctness fixes: an id the domain refuses is the
// client's mistake (400), an expiration whose unit conversion overflows is the
// client's too, and a missing machine handle made reachable by a concurrent stop
// is a state the client can act on rather than a 500.

// TestCreateRefusesNamesThatAreNotNames: "." and ".." are path components and an
// overlong name overruns every fixed buffer it is copied into. Each is refused
// before Materialize, Network.Attach or Boot — the recorder proves the absence.
func TestCreateRefusesNamesThatAreNotNames(t *testing.T) {
	long := nameOfLen(domain.MaxSandboxIDLen + 1)
	for _, tc := range []struct{ label, name string }{
		{label: "dot", name: "."},
		{label: "dotdot", name: ".."},
		{label: "too-long", name: long},
	} {
		t.Run(tc.label, func(t *testing.T) {
			h := newHarness(t)
			rec := h.post(t, "/v3/sandboxes", createBody(tc.name))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodeBadRequest {
				t.Errorf("error.code = %q, want %q", code, CodeBadRequest)
			}
			for _, call := range h.rec.Calls() {
				if call == "runtime.Boot" || call == "artifact.Materialize" || call == "network.Attach" {
					t.Fatalf("a refused name reached %s", call)
				}
			}
		})
	}
}

// TestCreateAcceptsTheLongestNameTheDomainAllows: the bound is not a wall, and
// a refused name leaves nothing behind.
func TestCreateAcceptsTheLongestNameTheDomainAllows(t *testing.T) {
	name := nameOfLen(domain.MaxSandboxIDLen)
	h := newHarness(t)
	rec := h.post(t, "/v3/sandboxes", createBody(name))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a %d-character name; body %s",
			rec.Code, len(name), rec.Body.String())
	}
	if ids := h.repo.IDs(); len(ids) != 1 || ids[0] != name {
		t.Fatalf("repo ids = %v, want [%s]", ids, name)
	}
}

// TestCreateFromSnapshotRefusesABadName: the source path validates the name too,
// and does it before the restore.
func TestCreateFromSnapshotRefusesABadName(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "oksrc").Snapshot

	body := []byte(`{"projectId":"prj_x","name":"..","source":{"type":"snapshot","snapshotId":"` + snap.ID + `"}}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeBadRequest {
		t.Errorf("error.code = %q, want %q", code, CodeBadRequest)
	}
	if got := h.store.Restores(); len(got) != 0 {
		t.Fatalf("the refused create restored %v", got)
	}
}

// TestSnapshotExpirationOverflowIs400: the wire carries milliseconds in an
// int64, and the conversion to a time.Duration multiplies by 1e6 — a value above
// that ceiling wraps and names a deadline in the past, so the request is refused
// before the VM is stopped.
func TestSnapshotExpirationOverflowIs400(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "expof")
	stopsBefore := len(h.runtimeStops())
	createdBefore := len(h.store.Created())

	ceiling := int64(math.MaxInt64 / int64(time.Millisecond))
	for _, ms := range []int64{ceiling + 1, math.MaxInt64} {
		rec := h.snapshotSession(t, created.Session.ID, jsonWatch(ms))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expiration %d: status = %d, want 400; body %s", ms, rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != CodeBadRequest {
			t.Errorf("expiration %d: error.code = %q, want %q", ms, code, CodeBadRequest)
		}
		if got := len(h.runtimeStops()) - stopsBefore; got != 0 {
			t.Fatalf("expiration %d: the VM was stopped for a request that cannot be served", ms)
		}
		if n := len(h.store.Created()) - createdBefore; n != 0 {
			t.Fatalf("expiration %d: %d snapshots captured", ms, n)
		}
	}
}

// TestSnapshotExpirationNegativeStays400 pins the check that was already there.
func TestSnapshotExpirationNegativeStays400(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "expng")
	rec := h.snapshotSession(t, created.Session.ID, []byte(`{"expiration":-1}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
}

// TestCommandOnASandboxWithNoMachineIsNotA500: the handle can be gone — a stop
// dropped it — while the aggregate still reports Ready. The client gets the
// managed state code, and a 500 would invite a retry of a condition only the
// daemon can fix.
func TestCommandOnASandboxWithNoMachineIsNotA500(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "ghostvm")
	sb, err := h.repo.Get("ghostvm")
	if err != nil {
		t.Fatalf("repo get: %v", err)
	}
	h.machines.Drop(sb.MachineRef()) // the aggregate still says Ready

	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/cmd",
		[]byte(`{"command":"true","args":[]}`))
	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("status = 500 for a missing machine handle; body %s", rec.Body.String())
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxNotReady {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxNotReady)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "ghostvm") {
		t.Errorf("message %q does not name the sandbox", msg)
	}
}

// TestCommandWhileAVerbHoldsTheLockIsServed: a command arriving while a stop or
// a snapshot owns the sandbox lock is not refused by the command path. The state
// the handler reads decides — a Ready sandbox serves it — because the lock
// serializes verbs that change the VM, not commands.
func TestCommandWhileAVerbHoldsTheLockIsServed(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "busycmd")

	release, err := h.locks.Acquire(t.Context(), "busycmd")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/cmd",
		[]byte(`{"command":"true","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; a Ready sandbox serves a command; body %s", rec.Code, rec.Body.String())
	}
}

// TestCommandRaceWithAStopIsAStateCode: the handle vanishes between the
// handler's Ready check and the guest start, exactly as a stop dropping it mid-
// flight does. The answer is the state the sandbox is in — 409 here, because the
// aggregate is Failed — never a 500 carrying "machine not found".
func TestCommandRaceWithAStopIsAStateCode(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "racedcmd")
	sb, err := h.repo.Get("racedcmd")
	if err != nil {
		t.Fatalf("repo get: %v", err)
	}
	// The sandbox is Ready when the handler reads it; by the time the use case
	// resolves the handle, both the handle and the state have moved.
	h.machines.Drop(sb.MachineRef())
	if err := sb.Advance(domain.StateStopping); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := sb.Advance(domain.StateFailed); err != nil {
		t.Fatalf("setup: %v", err)
	}

	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/cmd",
		[]byte(`{"command":"true","args":[]}`))
	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("status = 500 for a handle lost to a stop; body %s", rec.Body.String())
	}
	// The session route re-reads and refuses by state BEFORE the use case runs.
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxNotResumable {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxNotResumable)
	}
}

// TestDuplicateStopIsIdempotent: a stop of a sandbox another stop already
// stopped is 200 with the stopped body, not a conflict. The SDK's withResume
// retries 410/422 only, so a 409 here would be a dead end.
func TestDuplicateStopIsIdempotent(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "dupstop")

	first := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if first.Code != http.StatusOK {
		t.Fatalf("first stop: status = %d; body %s", first.Code, first.Body.String())
	}
	second := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if second.Code != http.StatusOK {
		t.Fatalf("second stop: status = %d, want 200 (idempotent); body %s", second.Code, second.Body.String())
	}
}

// TestStopWhileASnapshotHoldsTheSandboxIsRetried: a sandbox captured elsewhere
// is Snapshotting, and a stop of it is the 422 sandbox_snapshotting the SDK
// retries — the state, not a busy lock.
func TestStopWhileASnapshotHoldsTheSandboxIsRetried(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "stoppednsnap")
	sb, err := h.repo.Get("stoppednsnap")
	if err != nil {
		t.Fatalf("repo get: %v", err)
	}
	if err := sb.Advance(domain.StateSnapshotting); err != nil {
		t.Fatalf("setup: %v", err)
	}

	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxSnapshotting {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxSnapshotting)
	}
}

// TestErrorStatusMapsTheLostHandle keeps the dispatcher's table total: the
// sentinel a vanished handle reaches it with is the managed 409, not a 500.
func TestErrorStatusMapsTheLostHandle(t *testing.T) {
	status, body := errorStatus(domain.ErrMachineNotFound)
	if status != http.StatusConflict {
		t.Errorf("status = %d, want %d", status, http.StatusConflict)
	}
	if body.Err.Code != CodeSandboxNotReady {
		t.Errorf("error.code = %q, want %q", body.Err.Code, CodeSandboxNotReady)
	}
}

// TestStopWhileAVerbHoldsTheLockPicksUpTheState: a stop parked behind another
// verb re-reads the aggregate once it has the lock. Here the other verb left the
// sandbox Snapshotting, so the stop answers the retryable 422 — not a 409 the
// SDK never retries.
func TestStopWhileAVerbHoldsTheLockPicksUpTheState(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "busystop")
	sb, err := h.repo.Get("busystop")
	if err != nil {
		t.Fatalf("repo get: %v", err)
	}

	release, err := h.locks.Acquire(t.Context(), "busystop")
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	done := make(chan int, 1)
	go func() {
		rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
		done <- rec.Code
	}()
	// The other verb moves the sandbox while the stop waits, then lets it in.
	if err := sb.Advance(domain.StateSnapshotting); err != nil {
		t.Fatalf("setup: %v", err)
	}
	release()

	select {
	case code := <-done:
		if code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422; the stop observed the state under the lock", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stop never returned: it did not wait for the lock")
	}
}

// nameOfLen builds a legal-charset name of exactly n characters.
func nameOfLen(n int) string { return strings.Repeat("a", n) }

// jsonWatch encodes a snapshot body carrying ms as its expiration.
func jsonWatch(ms int64) []byte {
	body, err := json.Marshal(map[string]int64{"expiration": ms})
	if err != nil {
		panic(err)
	}
	return body
}
