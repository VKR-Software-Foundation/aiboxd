package usecase

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/shared/kernel"
)

// ErrSandboxStopped is the refusal for a command (or any other exec-like verb)
// aimed at a sandbox whose guest is gone.
//
// It exists because a stopped sandbox still DESCRIBES itself: GET is 200 with
// session.status stopped, so a client can hold a handle it can no longer use. The
// command route is where that becomes visible, and the HTTP layer renders this
// sentinel as 410 sandbox_stopped.
//
// # 410 is THE signal, not a forbidden status
//
// Resume exists (stop preserves the writable rootfs, GET ?resume=true boots a new
// session epoch from it), so 410 sandbox_stopped is exactly what tells the SDK's
// withResume to resume. The scoping that still matters is that snapshot_not_found
// is emitted only on the snapshot-scoped routes withResume does not wrap, never
// here.
var ErrSandboxStopped = errors.New("sandbox is stopped")

// ErrSandboxStopping is the refusal for a request that arrives while a stop is in
// flight. It is transient by construction — the stop finishes and the sandbox
// becomes Stopped or Failed — so the HTTP layer renders it as 422
// sandbox_stopping, one of the two codes the SDK's withResume retries
// (sandbox.js:44-49) rather than surfacing.
var ErrSandboxStopping = errors.New("sandbox is stopping")

// ErrSandboxFailed marks an error that LEFT the sandbox Failed: a teardown that
// did not finish, so the sandbox has no bootable disk and no legal transition out
// of Failed. It is NOT "unrecoverable": a stop of a Failed sandbox is a cleanup
// retry (stop.go stopFailed), so the HTTP layer renders it as 409
// sandbox_not_ready — the state, plus the retry the route offers — rather than a
// 500 or a permanent refusal.
var ErrSandboxFailed = errors.New("sandbox is failed")

// ErrSandboxSnapshotting is the same transient refusal while the writable rootfs
// is being captured: 422 sandbox_snapshotting (sandbox.js:47-48). It is separate
// from ErrSandboxStopping because the capture is the long half of a stop and a
// client retrying on it needs a distinct reason.
var ErrSandboxSnapshotting = errors.New("sandbox is snapshotting")

// ErrSandboxNotResumable refuses explicit resume=true on a stopped sandbox that
// has no preserved writable rootfs. Resume exists, so this is NOT "resume is
// unimplemented": it is "this stop discarded the disk", which no retry can
// change — 409 sandbox_not_resumable.
var ErrSandboxNotResumable = errors.New("sandbox has no preserved rootfs to resume")

// ErrCompensated is wrapped into the error returned by CreateSandbox when a later
// step failed and earlier side effects were rolled back. The original cause stays
// reachable via errors.Is/As, and any compensation error is joined in so a caller
// can detect a leaked resource.
var ErrCompensated = errors.New("sandbox creation failed; side effects compensated")

// ErrNoResolver is returned when a create is asked for a sandbox with no
// nameserver to give the guest. It fails BEFORE anything is booted: a guest with
// no resolver reaches Ready and then fails every name lookup with "bad address",
// which reads like a network bug and is not one.
var ErrNoResolver = errors.New("no guest resolver configured")

// ErrAtCapacity is returned when a create would exceed the operator's
// -max-sandboxes limit. It is returned at the TOP of the create path, before any
// provisioning, so the refusal has no side effect to compensate.
//
// It is a distinct sentinel rather than a message because the HTTP adapter maps
// it to its own status and code, and a string match there would be the second
// parser of a fact this package already knows.
var ErrAtCapacity = errors.New("sandbox capacity exhausted")

// ErrSandboxExists refuses a create that names a sandbox which is already there:
// 409 sandbox_exists. It is not the 404 getOrCreate creates on, so a duplicate
// name is a visible conflict rather than a silent adoption.
var ErrSandboxExists = errors.New("sandbox already exists")

// ErrImageAndSource is a create that names BOTH an image and a source snapshot.
// The two are mutually exclusive — one says "start from this image", the other
// "start from this captured disk" — so a command carrying both is a validation
// failure (400), not a precedence question the create would answer by guessing.
var ErrImageAndSource = errors.New("create names both an image and a source snapshot")

// ErrProcessSurvived marks a stop whose Runtime.Stop failed with the VMM still
// alive. It is separate from the runtime's own error (which stays reachable
// through errors.Is) because the CONSEQUENCE is what differs: the sandbox is
// Failed, its disk is neither preserved nor discarded (the VMM may still write
// it), and only the startup sweep may collect the file once no process holds it.
var ErrProcessSurvived = errors.New("sandbox process survived the stop")

// ErrSnapshotNotFound names a snapshot-scoped lookup with no snapshot. The HTTP
// layer renders it as 410 snapshot_not_found ONLY on the snapshot-scoped routes;
// on a sandbox route the resume signal is ErrSandboxStopped instead, because the
// fact a client can act on is "the sandbox stopped", not "a snapshot vanished".
//
// It is the kernel's value, aliased and not redeclared. A create that names a
// source snapshot and was wired without the create-from-snapshot seam raises it
// from here, but the fact it states is about the snapshot: a local errors.New with
// this text would match nothing the adapters compare against, and the 410 they map
// would silently become a 500. Unrelated sentinels in this file stay DISTINCT per
// slice (a slice reports what IT was handed); "not found" is one fact about one
// entity and must be matchable whichever slice noticed it.
//
// See internal/shared/kernel/snapshot_not_found.go for why neither slice owns it.
var ErrSnapshotNotFound = kernel.ErrSnapshotNotFound

// SettleFailed marks a sandbox Failed and joins every reason. It is the ONE
// implementation StopSandbox uses: a teardown that did not complete settles the
// sandbox the same way whichever verb asked for it.
//
// Failed is the honest answer: the teardown did not complete, so the sandbox is
// not one to resume — but it IS one to clean up, which is why the error carries
// its cause and a later stop retries the teardown.
//
// A state the aggregate REFUSES (the sandbox was already terminal, or moved under
// the caller) is joined into the result rather than dropped: a caller must not be
// told the sandbox is Failed when the transition was refused.
func SettleFailed(sb *model.Sandbox, errs []error) (*model.Sandbox, error) {
	errs = append(errs, fmt.Errorf("%w: %q will be cleaned up by stopping it again", ErrSandboxFailed, sb.ID()))
	if err := sb.Advance(model.StateFailed); err != nil {
		errs = append(errs, err)
	}
	return sb, errors.Join(errs...)
}

// teardownTimeout bounds the work a teardown does on a context of its own.
//
// It is generous compared to the request it outlives: a VMM kill, a netns
// deletion and a rename are each host-local, and the bound exists only so a
// wedged kernel call cannot pin a goroutine forever. Five seconds is the guest
// flush's budget; the teardown gets three of those.
const teardownTimeout = 15 * time.Second

// teardown returns a context for work that must finish even when the request that
// started it has gone away.
//
// A stop, a create's compensation and a resume's compensation all undo state the
// HOST holds — a VMM, a netns, a disk — and the client that asked for the
// operation has no bearing on whether that state exists. Inheriting the request
// context meant a client hang-up reached Detach, Preserve and Discard as
// context.Canceled: the teardown recorded a failure it never attempted, and the
// stop path then read that failure as "the network outlived the VM" and discarded
// the only resumable disk there was.
//
// The parent's VALUES are kept (a logger or a trace id rides through), only its
// cancellation is dropped. The result is still bounded, so a hung teardown is a
// timeout rather than a leak.
func teardown(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
}

// Teardown is the exported form of teardown, for a caller in a slice ABOVE this
// one — the snapshot capture — that must run its own teardown steps on a context
// a client hang-up cannot cancel. It is the same function, not a second policy:
// the bound and the cancellation rule have one owner.
func Teardown(ctx context.Context) (context.Context, context.CancelFunc) { return teardown(ctx) }
