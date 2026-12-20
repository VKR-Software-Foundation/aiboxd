package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// TestStopSandboxBySessionResolvesTheSandbox pins the session-addressed entry
// point the HTTP stop route needs.
//
// The repository is keyed by sandbox name, but the route carries only a session
// id (everything session-scoped does), so the use case must resolve one to the
// other and then behave exactly as sandbox.StopSandbox does. Unknown sessions must stay
// a sandbox.ErrSandboxNotFound so the handler answers the same named 404 the
// other session routes use.
func TestStopSandboxBySessionResolvesTheSandbox(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))

	got, err := uc.StopSession(context.Background(), "sess_"+sb.ID())
	if err != nil {
		t.Fatalf("StopSession: %v", err)
	}
	if got == nil || got.ID() != sb.ID() {
		t.Fatalf("returned sandbox %v, want %q", got, sb.ID())
	}
	if got.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", got.State())
	}
}

// TestStopSessionIsIdempotent mirrors the name-addressed contract: a second
// stop over the session id is a nil no-op.
func TestStopSessionIsIdempotent(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	ctx := context.Background()

	if _, err := uc.StopSession(ctx, "sess_"+sb.ID()); err != nil {
		t.Fatalf("first stop: %v", err)
	}
	if _, err := uc.StopSession(ctx, "sess_"+sb.ID()); err != nil {
		t.Fatalf("second stop = %v, want nil", err)
	}
	if n := len(h.runtime.Stops()); n != 1 {
		t.Fatalf("runtime stopped %d times, want exactly 1", n)
	}
}

// TestStopSessionUnknownIsNotFound: an unknown session is the domain's own
// not-found, which the HTTP layer renders as the named 404.
func TestStopSessionUnknownIsNotFound(t *testing.T) {
	h := newSupport()
	uc := sandbox.NewStopSandbox(h.deps(), sandbox.NewRepo())
	if _, err := uc.StopSession(context.Background(), "sess_ghost"); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxNotFound", err)
	}
}

// TestStopSessionMalformedIsNotFound: an id sandbox.ParseSessionID refuses names no
// sandbox, so it is the same sandbox.ErrSandboxNotFound a never-created name is. The
// cases are the parser's own refusals — a bare prefix, a padded suffix, an
// explicit "sess_x_1", a double separator — asserted HERE because the route's
// contract is what a malformed id must produce, not what the parser rejects.
func TestStopSessionMalformedIsNotFound(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	h.rec.Reset()

	for _, id := range []string{
		"",
		"sess_",
		"not-a-session",
		"sb-1",
		"sess_" + sb.ID() + "_1",
		"sess_" + sb.ID() + "_0",
		"sess_" + sb.ID() + "_01",
		"sess_" + sb.ID() + "_x",
		// A second separator makes the epoch half unparseable: ParseSessionID
		// splits at the LAST '_' and "9_9" is not a digit string.
		"sess_" + sb.ID() + "_9_9",
	} {
		if _, err := uc.StopSession(context.Background(), id); !errors.Is(err, sandbox.ErrSandboxNotFound) {
			t.Errorf("StopSession(%q) = %v, want sandbox.ErrSandboxNotFound", id, err)
		}
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a malformed session id produced side effects: %v", got)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready untouched", sb.State())
	}
}

// TestStopStaleEpochIs410AndDoesNotStopCurrentEpoch: a stop addressed at a
// session that already ended is the resume signal (sandbox.ErrSandboxStopped, 410)
// and it must not touch the sandbox serving the CURRENT epoch.
//
// It is reached the way the wire reaches it: stop epoch 1, resume (epoch 2), then
// stop again with the OLD session id.
func TestStopStaleEpochIs410AndDoesNotStopCurrentEpoch(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	repo := repoWith(sb)

	stale := sb.CurrentSessionID()
	if _, err := sandbox.NewStopSandbox(h.deps(), repo).StopSession(context.Background(), stale); err != nil {
		t.Fatalf("stop epoch 1: %v", err)
	}
	if _, err := sandbox.NewResumeSandbox(h.deps(), repo).ResumeSandbox(context.Background(), sandbox.ResumeCommand{
		ID: sb.ID(), DNS: []string{"203.0.113.9"},
	}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if sb.State() != sandbox.StateReady || sb.CurrentSessionEpoch() != 2 {
		t.Fatalf("setup: state %v epoch %d, want Ready epoch 2", sb.State(), sb.CurrentSessionEpoch())
	}
	h.rec.Reset()

	got, err := sandbox.NewStopSandbox(h.deps(), repo).StopSession(context.Background(), stale)
	if !errors.Is(err, sandbox.ErrSandboxStopped) {
		t.Fatalf("stop %q = %v, want sandbox.ErrSandboxStopped", stale, err)
	}
	if got != nil {
		t.Fatalf("a stale-epoch stop returned %v, want nil: nothing was stopped", got)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v after a stale-epoch stop, want Ready: the current epoch was stopped", sb.State())
	}
	if sb.CurrentSessionEpoch() != 2 {
		t.Fatalf("epoch = %d after a stale-epoch stop, want 2 untouched", sb.CurrentSessionEpoch())
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a stale-epoch stop produced side effects: %v", got)
	}
}
