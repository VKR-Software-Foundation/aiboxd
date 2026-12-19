package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

// A stop whose teardown failed settles the sandbox Failed. Failed is terminal for
// RESUME, not for cleanup: POST /stop on it is a retry of the teardown, and the
// only answer that would brick the host is a refusal.

// TestStopOnAFailedSandboxIsACleanupRetry: a detach failure left the netns behind
// and the sandbox Failed. The next stop detaches, succeeds with 200, and leaves the
// sandbox Failed — resumable only through an explicit new create.
func TestStopOnAFailedSandboxIsACleanupRetry(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "failedstop")

	h.net.FailDetach(errors.New("netlink busy"))
	first := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if first.Code != http.StatusConflict {
		t.Fatalf("failed stop: status = %d, want 409; body %s", first.Code, first.Body.String())
	}
	sb, err := h.repo.Get("failedstop")
	if err != nil {
		t.Fatalf("repo get: %v", err)
	}
	if sb.State() != domain.StateFailed {
		t.Fatalf("state = %v, want Failed after the failed teardown", sb.State())
	}

	h.net.FailDetach(nil)
	second := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if second.Code != http.StatusOK {
		t.Fatalf("retry stop: status = %d, want 200; body %s", second.Code, second.Body.String())
	}
	if sb.State() != domain.StateFailed {
		t.Fatalf("state = %v, want Failed: cleanup does not resurrect a sandbox", sb.State())
	}
	if att := sb.Attachment(); att != nil && (att.NetworkID != "" || att.TAP != "") {
		t.Fatalf("attachment still names a live namespace/TAP %+v", att)
	}

	third := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if third.Code != http.StatusOK {
		t.Fatalf("duplicate stop on a clean Failed sandbox: status = %d, want 200; body %s",
			third.Code, third.Body.String())
	}
}

// TestResumeOfAFailedSandboxIsNotResumable: cleanup does not make the disk
// bootable. The 409 sandbox_not_resumable is the terminal answer.
func TestResumeOfAFailedSandboxIsNotResumable(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "failedresume")
	h.net.FailDetach(errors.New("netlink busy"))
	if rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil); rec.Code != http.StatusConflict {
		t.Fatalf("setup stop: status = %d; body %s", rec.Code, rec.Body.String())
	}

	rec := h.get(t, "/v2/sandboxes/failedresume?resume=true")
	if rec.Code != http.StatusConflict {
		t.Fatalf("resume of Failed: status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxNotResumable {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxNotResumable)
	}
}

// TestStopSurvivedErrorMessageNamesTheCleanup: the 409 for a surviving VMM used to
// say "try again" while a stop of the now-Failed sandbox was refused — a retry the
// API did not offer. It must name the operation that DOES work.
func TestStopSurvivedErrorMessageNamesTheCleanup(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "survivemsg")
	h.runtime.FailStop(errors.New("vmm still running"))

	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	msg := errorMessage(t, rec)
	if !strings.Contains(msg, "stop") {
		t.Errorf("message %q does not name the retry the route offers", msg)
	}
	if strings.Contains(msg, "cannot be stopped") {
		t.Errorf("message %q claims the sandbox cannot be stopped, which is now false", msg)
	}
}

// TestStopErrorRefusesNoFailedState keeps the dispatcher honest: no stop error maps
// a Failed state to a permanent refusal, because that is the state cleanup exists
// for.
func TestStopErrorRefusesNoFailedState(t *testing.T) {
	err := stopError(app.ErrProcessSurvived, "sess-x")
	if err == nil {
		t.Fatal("stopError returned nil for a surviving process")
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Err.Code == CodeSandboxNotResumable {
		t.Fatalf("stopError(ErrProcessSurvived) = %#v; a surviving VMM is cleanable, not terminal", err)
	}
}
