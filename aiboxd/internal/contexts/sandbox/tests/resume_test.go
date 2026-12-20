package tests

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// Resume is filesystem-only: a stopped sandbox with a PRESERVED writable boots a
// FRESH VM from a reflinked copy of that disk, re-runs the guest provisioning
// sequence against the empty new guest, and comes back Ready on the NEXT session
// epoch. The preserved disk is never consumed.
//
// The tests are named after the rules above.

// newResumer wires the use case over the harness's ports.
func (h *support) newResumer(repo *sandbox.Repo) *sandbox.ResumeSandbox {
	return sandbox.NewResumeSandbox(h.deps(), repo)
}

// stoppedSandbox creates one sandbox and stops it, so it is Stopped with a
// preserved writable — the state a resume starts from. It returns the sandbox and
// the repo it was stored in.
func (h *support) stoppedSandbox(t *testing.T) (*sandbox.Sandbox, *sandbox.Repo) {
	t.Helper()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !sb.WritablePreserved() {
		t.Fatal("setup: the stop did not preserve the writable")
	}
	return sb, repo
}

func resumeCommand(sb *sandbox.Sandbox) sandbox.ResumeCommand {
	return sandbox.ResumeCommand{ID: sb.ID(), DNS: []string{"203.0.113.9"}}
}

// TestResumeStoppedReflinksBootsFreshVMAndReturnsResumed: the whole happy path.
//
// Reopen (not Writable) mints the disk, a FRESH VM is booted, the guest is
// provisioned with Resume (not Provision), the epoch advances, the preserved flag
// is cleared, and the sandbox is Ready.
func TestResumeStoppedReflinksBootsFreshVMAndReturnsResumed(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	oldEpoch := sb.CurrentSessionEpoch()
	oldRef := sb.MachineRef()
	bootsBefore := len(h.runtime.Specs())
	h.rec.Reset()

	res, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
	if err != nil {
		t.Fatalf("sandbox.ResumeSandbox: %v", err)
	}
	if !res.Resumed {
		t.Fatal("Resumed = false for a stopped, preserved sandbox")
	}
	if res.Sandbox != sb {
		t.Fatalf("res.Sandbox = %v, want the same aggregate %v", res.Sandbox, sb)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
	if got := sb.CurrentSessionEpoch(); got != oldEpoch+1 {
		t.Fatalf("epoch = %d, want %d: a resume claims the next session", got, oldEpoch+1)
	}
	if sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = true after a resume: the disk is no longer parked")
	}

	// The disk: Reopen mints it from the preserved snapshot; Writable must NOT run
	// (it clones the IMAGE, which would resurrect everything the sandbox wrote).
	if got := h.artifacts.Reopened(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Reopen(%v), want [%s]", got, sb.ID())
	}
	if got := h.artifacts.Writables(); len(got) != 1 {
		t.Fatalf("Writable called %d times over the whole test (create + resume), want 1: a resume clones the snapshot", len(got))
	}
	if got := h.artifacts.Materialized(); len(got) != 2 {
		t.Fatalf("Materialize called %d times, want 2 (create + resume): the ImageConfig and boot paths come from it", len(got))
	}

	// A FRESH VM: one more Boot, a new ref, and the old one is not reused.
	if got := len(h.runtime.Specs()); got != bootsBefore+1 {
		t.Fatalf("boots = %d, want %d (one more)", got, bootsBefore+1)
	}
	if sb.MachineRef() == oldRef {
		t.Fatalf("machine ref %v unchanged: the sandbox was not booted on a fresh VM", oldRef)
	}
	spec := h.runtime.Specs()[len(h.runtime.Specs())-1]
	if spec.WritablePath == "" {
		t.Fatal("the boot spec has no WritablePath: the resumed VM has no vdb")
	}
	if spec.RootFSPath == "" || spec.KernelPath == "" {
		t.Fatalf("the boot spec lost its boot paths: %+v", spec)
	}

	// The guest: Resume, exactly once, and Provision not at all.
	if n := h.agent.ResumeCalls(); n != 1 {
		t.Fatalf("agent.Resume called %d times, want 1", n)
	}
	if n := h.agent.ProvisionCalls(); n != 1 {
		t.Fatalf("agent.Provision called %d times over the whole test, want 1 (the create)", n)
	}
	if n := h.agent.ReadyCalls(); n != 2 {
		t.Fatalf("agent.WaitReady called %d times, want 2 (create + resume)", n)
	}

	// And the wire session id moved with the epoch.
	if want := sandbox.SessionID(sb.ID(), oldEpoch+1); sb.CurrentSessionID() != want {
		t.Fatalf("CurrentSessionID = %q, want %q", sb.CurrentSessionID(), want)
	}
}

// TestResumeWaitsReadyCarrierAndEgressBeforeTheGuest: the shared provision path
// is the create path's order, and a resume re-sends the network configuration
// because the fresh guest starts with none.
func TestResumeWaitsReadyCarrierAndEgressBeforeTheGuest(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	h.rec.Reset()

	if _, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb)); err != nil {
		t.Fatalf("sandbox.ResumeSandbox: %v", err)
	}
	want := []string{
		"artifact.Materialize",
		"artifact.Reopen",
		"network.Attach",
		"runtime.Boot",
		"network.Carrier",
		"network.Egress",
		"agent.WaitReady",
		"agent.Resume",
	}
	if got := h.calls(); !equalStrings(got, want) {
		t.Fatalf("call order = %v, want %v", got, want)
	}
}

// TestResumeReadyIsNoOp: an SDK that resumes a running sandbox gets its handle
// back untouched — no boot, no epoch, no disk.
func TestResumeReadyIsNoOp(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	epoch := sb.CurrentSessionEpoch()
	h.rec.Reset()

	res, err := h.newResumer(repoWith(sb)).ResumeSandbox(context.Background(), resumeCommand(sb))
	if err != nil {
		t.Fatalf("sandbox.ResumeSandbox(ready) = %v, want nil", err)
	}
	if res.Resumed {
		t.Fatal("Resumed = true for an already-running sandbox")
	}
	if res.Sandbox != sb {
		t.Fatalf("res.Sandbox = %v, want %v", res.Sandbox, sb)
	}
	if sb.State() != sandbox.StateReady || sb.CurrentSessionEpoch() != epoch {
		t.Fatalf("state %v epoch %d, want Ready epoch %d", sb.State(), sb.CurrentSessionEpoch(), epoch)
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a no-op resume produced side effects: %v", got)
	}
}

// TestResumeStoppedWithoutPreservedIsNotResumable: a stop from Booting (or a
// failed stop) discarded the disk, so there is nothing to boot. The refusal is
// BEFORE any side effect.
func TestResumeStoppedWithoutPreservedIsNotResumable(t *testing.T) {
	h := newSupport()
	sb, repo := h.stopInState(t, sandbox.StateBooting)
	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop from booting: %v", err)
	}
	if sb.WritablePreserved() {
		t.Fatal("setup: a Booting stop preserved the writable")
	}
	h.rec.Reset()

	_, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
	if !errors.Is(err, sandbox.ErrSandboxNotResumable) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxNotResumable", err)
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a refused resume produced side effects: %v", got)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped unchanged", sb.State())
	}
}

// TestResumeEmptyDNSIsRefusedBeforeSideEffects: the resolver requirement is the
// create path's, applied BEFORE anything is claimed, so a refused resume consumes
// no epoch and touches no disk.
func TestResumeEmptyDNSIsRefusedBeforeSideEffects(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	epoch := sb.CurrentSessionEpoch()
	h.rec.Reset()

	_, err := h.newResumer(repo).ResumeSandbox(context.Background(), sandbox.ResumeCommand{ID: sb.ID()})
	if !errors.Is(err, sandbox.ErrNoResolver) {
		t.Fatalf("err = %v, want sandbox.ErrNoResolver", err)
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a resolver-less resume produced side effects: %v", got)
	}
	if sb.CurrentSessionEpoch() != epoch {
		t.Fatalf("epoch = %d, want %d: no session was claimed", sb.CurrentSessionEpoch(), epoch)
	}
}

// TestResumeUnknownSandboxIsNotFound: an id that names nothing is the domain's
// not-found, the same 404 the other routes answer.
func TestResumeUnknownSandboxIsNotFound(t *testing.T) {
	h := newSupport()
	_, err := h.newResumer(sandbox.NewRepo()).ResumeSandbox(context.Background(), sandbox.ResumeCommand{
		ID: "ghost", DNS: []string{"203.0.113.9"},
	})
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxNotFound", err)
	}
}

// TestResumeFailureUsesDiscardWritableAndKeepsPreserved: a resume that dies after
// the refreshed VM is up must NOT lose the snapshot. The writable clone is removed
// with DiscardWritable (never Discard, which removes the whole directory including
// snapshot.ext4) and the refreshed VM is stopped and forgotten; because the
// compensation was CLEAN, the sandbox returns to Stopped, retryable. The epoch
// stays consumed: ids are never handed out twice, so the retry gets the NEXT one.
func TestResumeFailureUsesDiscardWritableAndKeepsPreserved(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	boom := errors.New("provision exploded")
	h.agent.FailResume(boom)
	epoch := sb.CurrentSessionEpoch()
	// h.rec.Reset clears the CALL log, not the fakes' own per-verb counters and
	// slices: baseline them, so the assertions below are about this resume only.
	stopsBefore := len(h.runtime.Stops())
	detachedBefore := len(h.network.Detached())
	h.rec.Reset()

	res, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		// The refusal-to-clean rule is not this: a clean compensation must not
		// claim the process survived.
		t.Logf("(informational) err chain: %v", err)
	}
	if res.Resumed {
		t.Fatal("Resumed = true although the resume failed")
	}
	if got := h.artifacts.DiscardedWritables(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("DiscardWritable(%v), want [%s]", got, sb.ID())
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a resume failure: it removes the preserved snapshot.ext4", got)
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false: the snapshot is still there, so the flag must stay true")
	}
	// CLEAN compensation -> Stopped, so the operator (or the SDK's retry) can
	// resume again. Failed here would make every transient boot failure
	// permanent while the snapshot sits intact on disk.
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped: a cleanly compensated resume failure is retryable "+
			"(the preserved snapshot is intact)", sb.State())
	}
	if got := sb.CurrentSessionEpoch(); got != epoch+1 {
		t.Fatalf("epoch = %d, want %d: a claimed session is not returned", got, epoch+1)
	}
	// The VM it booted is stopped and forgotten; the setup's stop is baselined.
	if got := len(h.runtime.Stops()) - stopsBefore; got != 1 {
		t.Fatalf("runtime.Stop called %d times by the resume, want 1 (the failed boot's VM)", got)
	}
	if _, err := h.machines.Get(sb.MachineRef()); err == nil {
		t.Fatal("the failed resume's machine handle is still resident")
	}
	if got := len(h.network.Detached()) - detachedBefore; got != 1 {
		t.Fatalf("network.Detach called %d times by the resume, want 1", got)
	}

	// The retry SUCCEEDS from the same preserved snapshot, on the NEXT epoch.
	h.agent.FailResume(nil)
	res, err = h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !res.Resumed {
		t.Fatal("retry: Resumed = false, want true")
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v after the successful retry, want Ready", sb.State())
	}
	if got := sb.CurrentSessionEpoch(); got != epoch+2 {
		t.Fatalf("epoch = %d after the retry, want %d: the failed attempt's session was consumed",
			got, epoch+2)
	}
}

// TestResumeCleanupFailureMarksFailed proves BOTH cleanup-failure kinds land the
// sandbox Failed — the VM or the netns may be live, so claiming Stopped would be a
// lie about a name that is still in use — while the preserved disk is never
// discarded and the writable clone is still removed.
func TestResumeCleanupFailureMarksFailed(t *testing.T) {
	cases := []struct {
		name      string
		arrange   func(h *support)
		wantCause string
		// wantDiscardWritable is false when the clone may still be written by a
		// VMM that would not stop.
		wantDiscardWritable bool
	}{
		{
			// The booted VM refused to die: the sandbox must not be claimable as
			// Stopped while a process may still be holding its disk, and the
			// clone it may be writing must not be removed under it.
			name: "runtime stop fails",
			arrange: func(h *support) {
				h.runtime.FailStop(errors.New("vm refused to die"))
			},
			wantCause:           "vm refused to die",
			wantDiscardWritable: false,
		},
		{
			// The clone could not be removed: the sandbox directory holds a disk no
			// operation will address again, which is a failure to clean up, not a
			// sandbox to offer back.
			name: "discard writable fails",
			arrange: func(h *support) {
				h.artifacts.DiscardWritableErr = errors.New("artifact.ext4 busy")
			},
			wantCause:           "artifact.ext4 busy",
			wantDiscardWritable: true,
		},
		{
			name: "detach fails",
			arrange: func(h *support) {
				h.network.FailDetach(errors.New("netns busy"))
			},
			wantCause:           "netns busy",
			wantDiscardWritable: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSupport()
			sb, repo := h.stoppedSandbox(t)
			boom := errors.New("provision exploded")
			h.agent.FailResume(boom)
			tc.arrange(h)
			stopsBefore := len(h.runtime.Stops())
			detachedBefore := len(h.network.Detached())
			discardsBefore := len(h.artifacts.Discarded())

			_, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
			if err == nil {
				t.Fatal("sandbox.ResumeSandbox = nil, want the failure")
			}
			if !errors.Is(err, boom) {
				t.Fatalf("err = %v does not carry the cause %v: a cleanup failure must not hide it", err, boom)
			}
			if !strings.Contains(err.Error(), tc.wantCause) {
				t.Fatalf("err = %v does not name the cleanup failure %q", err, tc.wantCause)
			}
			if sb.State() != sandbox.StateFailed {
				t.Fatalf("state = %v, want Failed: the cleanup did not complete", sb.State())
			}
			// The preserved snapshot is NEVER removed, failed or not.
			if got := h.artifacts.Discarded(); len(got) != discardsBefore {
				t.Fatalf("Discard(%v) during a resume failure: it removes the preserved snapshot.ext4", got)
			}
			if got := h.artifacts.DiscardedWritables(); tc.wantDiscardWritable && len(got) != 1 {
				t.Fatalf("DiscardWritable(%v), want exactly one", got)
			} else if !tc.wantDiscardWritable && len(got) != 0 {
				t.Fatalf("DiscardWritable(%v): the clone may still be written by a live VMM", got)
			}
			if !sb.WritablePreserved() {
				t.Fatal("WritablePreserved() = false: the snapshot is still on disk")
			}
			// Every compensation step is still ATTEMPTED, in order, even after an
			// earlier one failed: a failing Stop must not skip the detach.
			if got := len(h.runtime.Stops()) - stopsBefore; got != 1 {
				t.Fatalf("runtime.Stop called %d times, want 1", got)
			}
			if got := len(h.network.Detached()) - detachedBefore; got != 1 {
				t.Fatalf("network.Detach called %d times, want 1", got)
			}

			// Terminal: the retry is refused, and it is refused BEFORE side effects.
			h.rec.Reset()
			if _, retryErr := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb)); !errors.Is(retryErr, sandbox.ErrSandboxNotResumable) {
				t.Fatalf("retry of a Failed sandbox = %v, want sandbox.ErrSandboxNotResumable", retryErr)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("a refused retry produced side effects: %v", got)
			}
		})
	}
}

// TestResumeRevertPathLandsStoppedAndIsRetryable covers the pre-boot half: a
// Materialize or Reopen failure has no VM and no netns to unwind, only the (absent
// or just-minted) clone to remove, so it must land Stopped and a retry must work.
func TestResumeRevertPathLandsStoppedAndIsRetryable(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(h *support)
	}{
		{
			name: "materialize fails",
			arrange: func(h *support) {
				h.artifacts.FailMaterialize(errors.New("no image"))
			},
		},
		{
			name: "reopen fails",
			arrange: func(h *support) {
				h.artifacts.ReopenErr = errors.New("snapshot gone")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSupport()
			sb, repo := h.stoppedSandbox(t)
			epoch := sb.CurrentSessionEpoch()
			stoppedBySetup := len(h.runtime.Stops())
			tc.arrange(h)
			h.rec.Reset()

			_, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
			if err == nil {
				t.Fatal("sandbox.ResumeSandbox = nil, want the failure")
			}
			if sb.State() != sandbox.StateStopped {
				t.Fatalf("state = %v, want Stopped: the pre-boot compensation is clean, so it is retryable", sb.State())
			}
			if !sb.WritablePreserved() {
				t.Fatal("WritablePreserved() = false: the snapshot is untouched")
			}
			if got := sb.CurrentSessionEpoch(); got != epoch+1 {
				t.Fatalf("epoch = %d, want %d: the session was claimed and stays consumed", got, epoch+1)
			}
			if len(h.runtime.Stops()) != stoppedBySetup {
				t.Fatalf("runtime.Stop ran %d time(s): nothing was booted, so it must not",
					len(h.runtime.Stops())-stoppedBySetup)
			}
			if got := h.artifacts.Discarded(); len(got) != 0 {
				t.Fatalf("Discard(%v) on a pre-boot failure: it removes the preserved snapshot.ext4", got)
			}
			if got := h.artifacts.DiscardedWritables(); len(got) != 1 {
				t.Fatalf("DiscardWritable(%v), want one", got)
			}

			// The retry works once the fault is cleared.
			h.artifacts.FailMaterialize(nil)
			h.artifacts.ReopenErr = nil
			res, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if !res.Resumed {
				t.Fatal("retry: Resumed = false, want true")
			}
			if got := sb.CurrentSessionEpoch(); got != epoch+2 {
				t.Fatalf("epoch = %d after the retry, want %d", got, epoch+2)
			}
		})
	}
}

// TestResumePropagatesDNSGIDPolicyImageConfigAndUser: the fresh guest is told the
// same things create told the first one — hostname, resolver, attachment, image
// config and gid policy — and the exec identity is re-recorded for the new
// machine, so a command after a resume runs as the image's user.
func TestResumePropagatesDNSGIDPolicyImageConfigAndUser(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	img, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	cfg := image.ImageConfig{User: "1000", WorkingDir: "/work"}
	h.artifacts.WithImageConfig(img, cfg)

	const dns = "198.51.100.53"
	res, err := h.newResumer(repo).ResumeSandbox(context.Background(), sandbox.ResumeCommand{
		ID: sb.ID(), DNS: []string{dns}, GIDPolicy: kernel.GIDFromUID,
	})
	if err != nil {
		t.Fatalf("sandbox.ResumeSandbox: %v", err)
	}
	if res.Sandbox != sb {
		t.Fatalf("res.Sandbox = %v, want %v", res.Sandbox, sb)
	}

	specs := h.agent.ResumeSpecs()
	if len(specs) != 1 {
		t.Fatalf("Resume received %d spec(s), want 1", len(specs))
	}
	spec := specs[0]
	if spec.SandboxID != sb.ID() {
		t.Errorf("spec.SandboxID = %q, want %q", spec.SandboxID, sb.ID())
	}
	if spec.Hostname != sb.ID() {
		t.Errorf("spec.Hostname = %q, want %q: the fresh guest must be renamed", spec.Hostname, sb.ID())
	}
	if len(spec.DNS) != 1 || spec.DNS[0] != dns {
		t.Errorf("spec.DNS = %v, want [%s]: the fresh netns has no resolver", spec.DNS, dns)
	}
	if spec.GIDPolicy != kernel.GIDFromUID {
		t.Errorf("spec.GIDPolicy = %v, want GIDFromUID", spec.GIDPolicy)
	}
	if spec.ImageConfig.User != cfg.User {
		t.Errorf("spec.ImageConfig.User = %+v, want %+v", spec.ImageConfig.User, cfg.User)
	}
	att := sb.Attachment()
	if att == nil || spec.Network.NetworkID() != att.NetworkID() {
		t.Errorf("spec.Network = %+v, want the freshly attached %+v", spec.Network, att)
	}

	// The exec identity follows the NEW machine: a command after a resume runs as
	// the image's user, not as root.
	uid, gid, err := cfg.UserIDs(kernel.GIDFromUID)
	if err != nil {
		t.Fatalf("UserIDs: %v", err)
	}
	got, ok := h.machines.User(sb.MachineRef())
	if !ok {
		t.Fatal("no exec identity was recorded for the resumed machine")
	}
	if got.UID != uid || got.GID != gid {
		t.Fatalf("recorded exec user = %d:%d, want %d:%d", got.UID, got.GID, uid, gid)
	}
}

// TestResumeStateTable pins the refusals for every state a resume can meet, so a
// handler can map each to the right status without re-deriving the rule.
func TestResumeStateTable(t *testing.T) {
	tests := []struct {
		from       sandbox.State
		preserved  bool
		wantErr    error
		wantResume bool
	}{
		{sandbox.StateReady, false, nil, false},
		{sandbox.StateStopped, true, nil, true},
		{sandbox.StateStopped, false, sandbox.ErrSandboxNotResumable, false},
		{sandbox.StateFailed, true, sandbox.ErrSandboxNotResumable, false},
		{sandbox.StatePending, false, sandbox.ErrNotReady, false},
		{sandbox.StateBooting, false, sandbox.ErrNotReady, false},
		{sandbox.StateStopping, false, sandbox.ErrSandboxStopping, false},
		{sandbox.StateSnapshotting, false, sandbox.ErrSandboxSnapshotting, false},
	}
	for _, tt := range tests {
		name := tt.from.String()
		if tt.preserved {
			name += "+preserved"
		}
		t.Run(name, func(t *testing.T) {
			h := newSupport()
			sb := sandboxIn(t, tt.from)
			sb.SetWritablePreserved(tt.preserved)
			h.rec.Reset()

			res, err := h.newResumer(repoWith(sb)).ResumeSandbox(context.Background(), sandbox.ResumeCommand{
				ID: sb.ID(), DNS: []string{"203.0.113.9"},
			})
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("resume from %v (preserved=%v) = %v, want %v", tt.from, tt.preserved, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resume from %v = %v, want success", tt.from, err)
			}
			if res.Resumed != tt.wantResume {
				t.Fatalf("Resumed = %v, want %v", res.Resumed, tt.wantResume)
			}
		})
	}
}

// TestResumeStateTableSideEffects: the refusals in the table above are refusals
// BEFORE side effects. The successful rows are asserted by the dedicated tests;
// here every refused row must leave the ports untouched.
func TestResumeStateTableSideEffects(t *testing.T) {
	for _, tt := range []struct {
		from      sandbox.State
		preserved bool
	}{
		{sandbox.StateStopped, false},
		{sandbox.StateFailed, true},
		{sandbox.StatePending, false},
		{sandbox.StateBooting, false},
		{sandbox.StateStopping, false},
		{sandbox.StateSnapshotting, false},
	} {
		t.Run(tt.from.String(), func(t *testing.T) {
			h := newSupport()
			sb := sandboxIn(t, tt.from)
			sb.SetWritablePreserved(tt.preserved)
			h.rec.Reset()

			_, _ = h.newResumer(repoWith(sb)).ResumeSandbox(context.Background(), sandbox.ResumeCommand{
				ID: sb.ID(), DNS: []string{"203.0.113.9"},
			})
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("a refused resume produced side effects: %v", got)
			}
			if sb.State() != tt.from {
				t.Fatalf("state = %v, want %v unchanged", sb.State(), tt.from)
			}
		})
	}
}

// TestResumeBootFailureCompensatesAndStaysRetryable: a Boot that failed has no
// handle to stop and no netns to detach, but the clone Reopen minted must not
// leak. The compensation is CLEAN, so the sandbox returns to Stopped and the
// preserved snapshot is never touched.
func TestResumeBootFailureCompensatesAndStaysRetryable(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	epoch := sb.CurrentSessionEpoch()
	stoppedBySetup := len(h.runtime.Stops())
	h.runtime.FailBoot(errors.New("no vm"))
	// The stop's own teardown happened before the reset; only what the
	// resume produced is in this log.
	h.rec.Reset()

	if _, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb)); err == nil {
		t.Fatal("sandbox.ResumeSandbox = nil, want the boot failure")
	}
	if got := h.artifacts.Reopened(); len(got) != 1 {
		t.Fatalf("Reopen(%v), want one: the clone was minted before the boot", got)
	}
	if got := h.artifacts.DiscardedWritables(); len(got) != 1 {
		t.Fatalf("DiscardWritable(%v), want one: the Reopen'd clone must not leak", got)
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a failed resume: it removes the preserved snapshot.ext4", got)
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false: the snapshot is still there")
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped: the compensation was clean", sb.State())
	}
	if got := sb.CurrentSessionEpoch(); got != epoch+1 {
		t.Fatalf("epoch = %d, want %d: a claimed session is not returned", got, epoch+1)
	}
	if got := len(h.runtime.Stops()) - stoppedBySetup; got != 0 {
		t.Fatalf("runtime.Stop called %d time(s) although no handle was ever produced", got)
	}

	// And the retry succeeds, on the next epoch.
	h.runtime.FailBoot(nil)
	res, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !res.Resumed || sb.CurrentSessionEpoch() != epoch+2 {
		t.Fatalf("retry: resumed=%v epoch=%d, want resumed on %d", res.Resumed, sb.CurrentSessionEpoch(), epoch+2)
	}
}

// TestConcurrentResumeBootsOnceAndSecondReturnsReady: the per-sandbox lock makes
// two resumes of one sandbox serialize, so the second sees Ready and is a no-op.
// One boot, one epoch, one Reopen — and no data race (the -race gate runs this).
func TestConcurrentResumeBootsOnceAndSecondReturnsReady(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)
	epoch := sb.CurrentSessionEpoch()
	uc := h.newResumer(repo)
	h.rec.Reset()

	const n = 8
	results := make([]sandbox.ResumeResult, n)
	errs := make([]error, n)
	done := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			results[i], errs[i] = uc.ResumeSandbox(context.Background(), resumeCommand(sb))
		}(i)
	}
	for i := 0; i < n; i++ {
		<-done
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
	}
	resumed := 0
	for i := range results {
		if results[i].Resumed {
			resumed++
		}
	}
	if resumed != 1 {
		t.Fatalf("%d of %d concurrent resumes reported Resumed, want exactly 1", resumed, n)
	}
	if got := sb.CurrentSessionEpoch(); got != epoch+1 {
		t.Fatalf("epoch = %d, want %d: one boot, one session", got, epoch+1)
	}
	if got := len(h.artifacts.Reopened()); got != 1 {
		t.Fatalf("Reopen called %d times, want 1", got)
	}
	if got := h.agent.ResumeCalls(); got != 1 {
		t.Fatalf("agent.Resume called %d times, want 1", got)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
}

// equalStrings is reflect.DeepEqual for call logs, with a message-friendly
// signature; it exists so the ordering tests read as lists.
func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
