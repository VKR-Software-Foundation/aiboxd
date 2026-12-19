package app

import "errors"

var (
	// ErrMisconfigured is returned when Deps is missing a port.
	ErrMisconfigured = errors.New("misconfigured application")
	// ErrCompensated is wrapped into the error returned by CreateSandbox when
	// a later step failed and earlier side effects were rolled back. The
	// original cause stays reachable via errors.Is/As, and any compensation
	// error is joined in so a caller can detect a leaked resource.
	ErrCompensated = errors.New("sandbox creation failed; side effects compensated")
	// ErrNoResolver is returned when a create is asked for a sandbox with no
	// nameserver to give the guest. It fails BEFORE anything is booted: a guest
	// with no resolver reaches Ready and then fails every name lookup with
	// "bad address", which reads like a network bug and is not one.
	ErrNoResolver = errors.New("no guest resolver configured")
	// ErrAtCapacity is returned when a create would exceed the operator's
	// -max-sandboxes limit. It is returned at the TOP of the create path, before
	// any provisioning, so the refusal has no side effect to compensate.
	//
	// It is a distinct sentinel rather than a message because the HTTP adapter
	// maps it to its own status and code, and a string match there would be the
	// second parser of a fact this package already knows.
	ErrAtCapacity = errors.New("sandbox capacity exhausted")

	// ErrSandboxStopping is the refusal for a request that arrives while a stop
	// is in flight. It is transient by construction — the stop finishes and the
	// sandbox becomes Stopped or Failed — so the HTTP layer renders it as 422
	// sandbox_stopping, one of the two codes the SDK's withResume retries
	// (sandbox.js:44-49) rather than surfacing.
	ErrSandboxStopping = errors.New("sandbox is stopping")
	// ErrSandboxFailed marks an error that LEFT the sandbox Failed: a teardown
	// that did not finish, so the sandbox has no bootable disk and no legal
	// transition out of Failed. It is NOT "unrecoverable": a stop of a Failed
	// sandbox is a cleanup retry (stop.go:stopFailed), so the HTTP layer renders
	// it as 409 sandbox_not_ready — the state, plus the retry the route offers —
	// rather than a 500 or a permanent refusal.
	ErrSandboxFailed = errors.New("sandbox is failed")
	// ErrSandboxSnapshotting is the same transient refusal while the writable
	// rootfs is being captured: 422 sandbox_snapshotting (sandbox.js:47-48).
	// It is separate from ErrSandboxStopping because the capture is the long
	// half of a stop and a client retrying on it needs a distinct reason.
	ErrSandboxSnapshotting = errors.New("sandbox is snapshotting")
	// ErrSandboxNotResumable refuses explicit resume=true on a stopped sandbox
	// that has no preserved writable rootfs. Resume exists, so this is NOT
	// "resume is unimplemented": it is "this stop discarded the disk", which no
	// retry can change — 409 sandbox_not_resumable.
	ErrSandboxNotResumable = errors.New("sandbox has no preserved rootfs to resume")
	// ErrSnapshotNotFound names a snapshot-scoped lookup with no snapshot. The
	// HTTP layer renders it as 410 snapshot_not_found ONLY on the
	// snapshot-scoped routes; on a sandbox route the resume signal is
	// ErrSandboxStopped instead, because the fact a client can act on is "the
	// sandbox stopped", not "a snapshot vanished".
	ErrSnapshotNotFound = errors.New("snapshot not found")
	// ErrSandboxExists refuses a create that names a sandbox which is already
	// there: 409 sandbox_exists. It is not the 404 getOrCreate creates on, so a
	// duplicate name is a visible conflict rather than a silent adoption.
	ErrSandboxExists = errors.New("sandbox already exists")
	// ErrProcessSurvived marks a stop whose Runtime.Stop failed with the VMM still
	// alive. It is separate from the runtime's own error (which stays reachable
	// through errors.Is) because the CONSEQUENCE is what differs: the sandbox is
	// Failed, its disk is neither preserved nor discarded (the VMM may still write
	// it), and only the startup sweep may collect the file once no process holds
	// it.
	ErrProcessSurvived = errors.New("sandbox process survived the stop")
	// ErrImageAndSource is a create that names BOTH an image and a source
	// snapshot. The two are mutually exclusive — one says "start from this image",
	// the other "start from this captured disk" — so a command carrying both is a
	// validation failure (400), not a precedence question the create would answer
	// by guessing.
	ErrImageAndSource = errors.New("create names both an image and a source snapshot")
)
