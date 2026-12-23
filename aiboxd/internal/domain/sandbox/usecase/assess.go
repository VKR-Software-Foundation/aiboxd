package usecase

import (
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
)

// Assess returns the state-typed refusal for a sandbox that CANNOT serve a verb
// needing a live guest right now, or nil when it is Ready.
//
// It reads the aggregate ONCE (sb.Record()) and forwards to AssessRecord, so
// the state and WritablePreserved it decides on come from one observation
// rather than two lock acquisitions.
func Assess(sb *model.Sandbox) error {
	return AssessRecord(sb.Record())
}

// AssessRecord is the ONE state table: it answers "may this sandbox serve a
// live-guest verb now?" from a Record the caller already read under the
// aggregate's lock, or returns the state-typed refusal.
//
// # Why this is one function and not a switch per caller
//
// Exec, RunCommand, the snapshot service and the HTTP session routes all ask
// "may I touch this guest now?", and each used to spell the answer out. That is
// how a command and a session request on the same sandbox came to disagree: the
// tables drifted a state at a time, and nothing failed, because both were
// correct for the states their author had in mind. The table belongs here,
// beside the states it names, and the callers forward to it.
//
// # The table, and the wire status each sentinel becomes
//
//	Ready             → nil                     (proceed)
//	Stopped preserved → ErrSandboxStopped       410 sandbox_stopped      (the resume signal)
//	Stopped discarded → ErrSandboxNotResumable  409 sandbox_not_resumable (no disk; nothing retries)
//	Failed            → ErrSandboxNotResumable  409 sandbox_not_resumable (nothing consistent to boot)
//	Stopping          → ErrSandboxStopping      422 sandbox_stopping      (transient, retried)
//	Snapshotting      → ErrSandboxSnapshotting  422 sandbox_snapshotting  (transient, retried)
//	Pending/Booting   → ErrNotReady             409 sandbox_not_ready
//
// A stopped sandbox is the interesting case: the disk's fate decides whether the
// client's resume can ever work, so WritablePreserved — not the state alone —
// picks the sentinel. 410 is the SDK's resume trigger and 409 is its "do not
// retry", and telling them apart after the fact is impossible, so the answer has
// to be made here.
//
// 409 is NOT a resume code on purpose: withResume does not retry it, so a
// refusal with no cure stays an answer rather than a loop. 410 is what tells
// withResume to send ?resume=true. The two transient states are 422 because
// withResume retries them.
//
// The error NAMES the sandbox: a refusal a client or an operator reads has to
// identify which sandbox it is about.
func AssessRecord(rec model.SandboxRecord) error {
	id := rec.ID
	switch rec.State {
	case model.StateReady:
		return nil
	case model.StateStopped:
		if rec.WritablePreserved {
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
		return fmt.Errorf("%w: sandbox %q is %v", model.ErrNotReady, id, rec.State)
	}
}
