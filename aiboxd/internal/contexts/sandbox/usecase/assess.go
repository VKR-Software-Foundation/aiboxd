package usecase

import (
	"fmt"

	"aiboxd/internal/contexts/sandbox/model"
)

// Assess returns the state-typed refusal for a sandbox that CANNOT serve a verb
// needing a live guest right now, or nil when it is Ready.
//
// # Why this is one function and not a switch per caller
//
// Exec, RunCommand and the snapshot service all ask "may I touch this guest
// now?", and each used to spell the answer out. That is how a command and a
// session request on the same sandbox came to disagree: the tables drifted a
// state at a time, and nothing failed, because both were correct for the states
// their author had in mind. The table belongs here, beside the states it names,
// and the callers forward to it.
//
// # The table
//
//	Ready             → nil
//	Stopped preserved → ErrSandboxStopped       (410: the resume signal)
//	Stopped discarded → ErrSandboxNotResumable  (409: terminal, no retry)
//	Failed            → ErrSandboxNotResumable  (409: nothing to boot)
//	Stopping          → ErrSandboxStopping      (422: transient, retried)
//	Snapshotting      → ErrSandboxSnapshotting  (422: transient, retried)
//	Pending/Booting   → ErrNotReady             (409: not ready yet)
//
// A stopped sandbox is the interesting case: the disk's fate decides whether the
// client's resume can ever work, so WritablePreserved — not the state alone —
// picks the sentinel. 410 is the SDK's resume trigger and 409 is its "do not
// retry", and telling them apart after the fact is impossible, so the answer has
// to be made here.
//
// The error NAMES the sandbox: a refusal a client or an operator reads has to
// identify which sandbox it is about.
func Assess(sb *model.Sandbox) error {
	id := sb.ID()
	switch sb.State() {
	case model.StateReady:
		return nil
	case model.StateStopped:
		if sb.WritablePreserved() {
			return fmt.Errorf("%w: sandbox %q", ErrSandboxStopped, id)
		}
		return fmt.Errorf("%w: sandbox %q was stopped and its disk discarded", ErrSandboxNotResumable, id)
	case model.StateStopping:
		return fmt.Errorf("%w: sandbox %q", ErrSandboxStopping, id)
	case model.StateSnapshotting:
		return fmt.Errorf("%w: sandbox %q", ErrSandboxSnapshotting, id)
	case model.StateFailed:
		return fmt.Errorf("%w: sandbox %q failed", ErrSandboxNotResumable, id)
	default:
		return fmt.Errorf("%w: sandbox %q is %v", model.ErrNotReady, id, sb.State())
	}
}
