package shared

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"

	"errors"
)

// Session-scoped resolution.
//
// Every route under /v2/sandboxes/sessions/{sessionID} carries ONLY the session
// id, and a session id now names one BOOT of one sandbox rather than the
// sandbox itself: resume moves Stopped → Booting and advances the epoch, so the
// id a client holds can describe a boot that has ended.
//
// Two facts follow, and both live here so no route can get them wrong on its
// own:
//
//  1. The parse is STRICT (sandbox.ParseSessionID). An id it refuses names no
//     sandbox — the same named 404 a never-created name gets. Recovering the
//     sandbox id by stripping "sess_" would read "sess_a_2" as the sandbox
//     "a_2", which is a DIFFERENT sandbox that happens to share a prefix.
//  2. A parsed id whose epoch the sandbox has left is the RESUME SIGNAL
//     (410 sandbox_stopped). It is the answer withResume retries, so acting on
//     the CURRENT epoch because a stale client asked would let one client's
//     leftover id run a command, write a file or stop a sandbox another client
//     is using.
//
// # Why RefuseSession is not default-open
//
// The refusal table below is total over sandbox.State with no default branch that
// proceeds: a state added later fails to compile here rather than being served
// as if it were Ready.

// SessionTarget resolves {sessionID} to the sandbox and its parsed epoch, or
// returns the error the client should receive.
//
// The returned sandbox is the one the repo holds NOW; its epoch is checked
// against the id's. A caller that then needs the machine or a guest call reads
// the aggregate from this same value, so the state check and the work happen
// against one snapshot of the aggregate's lifecycle.
func SessionTarget(repo *sandbox.Repo, p httpx.Params) (sb *sandbox.Sandbox, epoch int, sessionID string, err error) {
	sessionID = p["sessionID"]
	sandboxID, epoch, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		return nil, 0, sessionID, httpx.Errorf(httpx.CodeSandboxNotFound, "session %q is not a session id", sessionID)
	}
	sb, getErr := repo.Get(sandboxID)
	if getErr != nil {
		if errors.Is(getErr, sandbox.ErrSandboxNotFound) {
			return nil, 0, sessionID, httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
		}
		return nil, 0, sessionID, getErr
	}
	if sb.CurrentSessionEpoch() != epoch {
		return nil, 0, sessionID, httpx.Errorf(httpx.CodeSandboxStopped,
			"session %q ended; sandbox %q now serves %q", sessionID, sandboxID, sb.CurrentSessionID())
	}
	return sb, epoch, sessionID, nil
}

// RefuseSession returns the refusal for a session-scoped request that reached a
// sandbox which cannot serve it, or nil when it can.
//
// The table is the contract, and every entry is a deliberate status:
//
//	Ready             → nil (proceed)
//	Stopped preserved → 410 sandbox_stopped      (the resume signal)
//	Stopped discarded → 409 sandbox_not_resumable (no disk; nothing retries)
//	Failed            → 409 sandbox_not_resumable (nothing consistent to boot)
//	Stopping          → 422 sandbox_stopping      (transient, retried)
//	Snapshotting      → 422 sandbox_snapshotting  (transient, retried)
//	Pending/Booting   → 409 sandbox_not_ready
//
// 409 is NOT a resume code on purpose: withResume does not retry it, so a
// refusal with no cure stays an answer rather than a loop.
func RefuseSession(sb *sandbox.Sandbox, sessionID string) error {
	switch sb.State() {
	case sandbox.StateReady:
		return nil
	case sandbox.StateStopped:
		if sb.WritablePreserved() {
			// The sandbox CAN be resumed; this request is simply not the one
			// that does it. 410 is what tells withResume to send ?resume=true.
			return httpx.Errorf(httpx.CodeSandboxStopped,
				"session %q: the sandbox is stopped; resume it (GET ?resume=true) or create a new one", sessionID)
		}
		return httpx.Errorf(httpx.CodeSandboxNotResumable,
			"session %q: the sandbox is stopped and its writable rootfs was not preserved, so it cannot be resumed", sessionID)
	case sandbox.StateFailed:
		return httpx.Errorf(httpx.CodeSandboxNotResumable,
			"session %q: the sandbox failed and has no snapshot to resume", sessionID)
	case sandbox.StateStopping:
		return httpx.Errorf(httpx.CodeSandboxStopping, "session %q: the sandbox is stopping", sessionID)
	case sandbox.StateSnapshotting:
		return httpx.Errorf(httpx.CodeSandboxSnapshotting, "session %q: the sandbox is snapshotting", sessionID)
	case sandbox.StatePending, sandbox.StateBooting:
		return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: the sandbox is %v", sessionID, sb.State())
	}
	// Unreachable: the switch is total over sandbox.State. Rather than guess at
	// the new state's meaning, refuse it as not-ready and let the compile-time
	// tests (TestSandboxStatusMappingIsTotal, TestRefuseSessionIsTotal) point at
	// the missing entry.
	var newState sandbox.State = sb.State()
	return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: the sandbox is %v, which this route does not serve", sessionID, newState)
}

// SessionForServing is the resolver + RefuseSession pair every exec-like
// session route uses: parse, epoch-check, then state-check.
//
// It returns the sandbox so a handler can resolve the machine or issue a guest
// call from the same aggregate the state check read.
func SessionForServing(repo *sandbox.Repo, p httpx.Params) (*sandbox.Sandbox, string, error) {
	sb, _, sessionID, err := SessionTarget(repo, p)
	if err != nil {
		return nil, sessionID, err
	}
	if err := RefuseSession(sb, sessionID); err != nil {
		return nil, sessionID, err
	}
	return sb, sessionID, nil
}

// SessionLookup resolves the path parameters to a sandbox id, or returns the
// error the client should receive. It is SessionForServing reduced to the two
// identifiers most session-scoped routes need.
func SessionLookup(repo *sandbox.Repo, p httpx.Params) (sandboxID, sessionID string, err error) {
	sb, sessionID, err := SessionForServing(repo, p)
	if err != nil {
		return "", sessionID, err
	}
	return sb.ID(), sessionID, nil
}

// ResumeError maps a resume use-case error to the client-facing one.
//
// NO BRANCH here answers 410. The request IS the resume, so a 410 would be
// withResume retrying its own answer forever; a state that cannot resume yet
// (Stopping, Snapshotting) is the 422 the SDK retries on, and one that cannot
// resume at all (a discarded disk, Failed) is a 409.
func ResumeError(err error, name string) error {
	switch {
	case errors.Is(err, sandbox.ErrNoResolver):
		// The client's to fix, exactly as on create: the daemon was started
		// without a resolver and every resume through it would boot a guest that
		// cannot resolve.
		return httpx.Errorf(httpx.CodeBadRequest, "resume sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrSandboxNotResumable):
		return httpx.Errorf(httpx.CodeSandboxNotResumable, "resume sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrSandboxStopping):
		return httpx.Errorf(httpx.CodeSandboxStopping, "resume sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrSandboxSnapshotting):
		return httpx.Errorf(httpx.CodeSandboxSnapshotting, "resume sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrNotReady):
		return httpx.Errorf(httpx.CodeSandboxNotReady, "resume sandbox %q: %v", name, err)
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		return httpx.Errorf(httpx.CodeSandboxNotFound, "sandbox %q not found", name)
	default:
		return httpx.Errorf(httpx.CodeInternal, "resume sandbox %q: %v", name, err)
	}
}

// StopError maps a stop use-case error to the client-facing one.
//
// The two transient sentinels are 422 (the same codes the session routes use for
// the same in-flight states). ErrProcessSurvived is 409 sandbox_not_ready: the
// sandbox still exists and something on the host is holding it, which is a
// conflict the operator sees and acts on — not a 500 (the daemon answered
// correctly) and not a 410 (the sandbox did not go away).
//
// This mapping was left to the implementer; this is the choice, and
// TestStopProcessSurvivedIsA409 pins it.
func StopError(err error, sessionID string) error {
	switch {
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, sandbox.ErrMachineNotFound):
		// A Ready aggregate whose handle is gone: 409, a conflict the client
		// waits out or repairs, not a 500 that invites a blind retry. A stop that
		// parked here observes the state under the lock and answers it instead.
		return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrSandboxStopped):
		// The use case owns the epoch check on this route, so a stale id arrives
		// here as the resume signal: 410, the same answer the exec-like routes
		// give, and what withResume retries into a fresh boot.
		return httpx.Errorf(httpx.CodeSandboxStopped, "session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrSandboxStopping):
		return httpx.Errorf(httpx.CodeSandboxStopping, "session %q: the sandbox is stopping", sessionID)
	case errors.Is(err, sandbox.ErrSandboxSnapshotting):
		return httpx.Errorf(httpx.CodeSandboxSnapshotting, "session %q: the sandbox is snapshotting", sessionID)
	case errors.Is(err, sandbox.ErrProcessSurvived):
		return httpx.Errorf(httpx.CodeSandboxNotReady,
			"session %q: the stop could not confirm the sandbox's VM exited, so nothing was preserved or discarded; stop it again to retry the teardown", sessionID)
	case errors.Is(err, sandbox.ErrSandboxFailed):
		// The teardown did not finish. The sandbox exists, is not bootable, and a
		// stop of it is a cleanup retry — so this is the state, plus the retry the
		// route offers, not a permanent refusal.
		return httpx.Errorf(httpx.CodeSandboxNotReady,
			"session %q: the sandbox's teardown did not finish (%v); stop it again to clean up", sessionID, err)
	case errors.Is(err, sandbox.ErrInvalidTransition):
		return httpx.Errorf(httpx.CodeSandboxNotResumable, "session %q: the sandbox cannot be stopped in its current state: %v", sessionID, err)
	default:
		return httpx.Errorf(httpx.CodeInternal, "stop session %q: %v", sessionID, err)
	}
}
