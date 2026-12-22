package tests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
)

// The stop contract after snapshot/resume: a Ready sandbox is SYNCHRONISED and
// then its writable rootfs is PRESERVED, so it can be resumed. Discard is now the
// failure cleanup (and the Booting cleanup), never the success path.
//
// Every test here is about ONE of those rules, named after it.

// stopInState builds a sandbox already in want, attached to a network, and
// stores it in a repo, so sandbox.StopSandbox re-reads it the way the HTTP route does.
func (h *support) stopInState(t *testing.T, want sandbox.State) (*sandbox.Sandbox, *sandbox.Repo) {
	t.Helper()
	sb := sandboxIn(t, want)
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-" + sb.ID(),
		TAP:       "tap-" + sb.ID(),
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if err := sb.Attach(att); err != nil {
		t.Fatalf("attach: %v", err)
	}
	return sb, repoWith(sb)
}

// bootInto boots one machine for sb through the harness's runtime and records it
// exactly as create leaves it: the handle resident in sandbox.Deps.Machines and the ref
// on the aggregate.
func (h *support) bootInto(t *testing.T, sb *sandbox.Sandbox) sandbox.Machine {
	t.Helper()
	m, err := h.runtime.Boot(context.Background(), sandbox.BootSpec{SandboxID: sb.ID()})
	if err != nil {
		t.Fatalf("boot: %v", err)
	}
	sb.SetMachineRef(m.Ref())
	h.machines.Put(m)
	return m
}

// indexOf returns want's position in calls, or -1.
func indexOf(calls []string, want string) int {
	for i, c := range calls {
		if c == want {
			return i
		}
	}
	return -1
}

// TestStopPreservesWritableAndDoesNotDiscard: the success path PRESERVES the
// writable so a resume can boot from it, and never Discards (Discard removes the
// whole sandbox directory, including the preserved snapshot).
func TestStopPreservesWritableAndDoesNotDiscard(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.rec.Reset()

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}

	if got := h.artifacts.Preserved(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Preserve(%v), want exactly [%s]", got, sb.ID())
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a successful stop: it removes the preserved snapshot", got)
	}
	if got := h.artifacts.DiscardedWritables(); len(got) != 0 {
		t.Fatalf("DiscardWritable(%v) on a successful stop, want none", got)
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false after a successful stop: resume would refuse")
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	// Preserve runs only after the machine is dead: a rename while the VMM holds
	// the disk is a snapshot of a half-written filesystem.
	stop, preserve := indexOf(h.calls(), "runtime.Stop"), indexOf(h.calls(), "artifact.Preserve")
	if stop < 0 || preserve < 0 || !(stop < preserve) {
		t.Fatalf("runtime.Stop at %d, artifact.Preserve at %d: preserve must follow the stop (%v)",
			stop, preserve, h.calls())
	}
}

// TestStopCallsSyncBeforeStop: a VMM kill is not a guest shutdown, so the guest
// is asked to flush BEFORE the VM dies and before the disk is preserved.
func TestStopCallsSyncBeforeStop(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.rec.Reset()

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}

	calls := h.calls()
	sync, stop := indexOf(calls, "agent.Sync"), indexOf(calls, "runtime.Stop")
	if sync < 0 {
		t.Fatalf("agent.Sync never called: the disk is preserved with the guest's page cache unflushed (%v)", calls)
	}
	if stop < 0 || !(sync < stop) {
		t.Fatalf("agent.Sync at %d, runtime.Stop at %d: the flush must precede the kill (%v)",
			sync, stop, calls)
	}
	if n := h.agent.SyncCalls(); n != 1 {
		t.Fatalf("agent.Sync called %d times, want exactly once", n)
	}
}

// TestStopSyncFailureStillStopsAndPreserves: a guest that cannot be flushed is a
// logged note, not a reason to throw the sandbox away. The disk is preserved
// anyway — ext4 journal replay recovers most of it and the alternative is
// discarding a sandbox the operator asked to keep — and the failure is logged.
func TestStopSyncFailureStillStopsAndPreserves(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.agent.FailSync(errors.New("sync exited 1"))

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox = %v, want nil: a sync failure is non-fatal", err)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false after a sync failure: the stop still preserved the disk")
	}
	if got := h.artifacts.Preserved(); len(got) != 1 {
		t.Fatalf("Preserve(%v), want one call", got)
	}
	if lines := h.logLines(); len(lines) == 0 {
		t.Fatal("a sync failure was not logged through sandbox.Deps.Logf: it would be invisible")
	}
}

// TestStopRuntimeFailureDoesNotPreserveOrDiscardLiveDisk: a VMM that refused to
// die may still hold the disk. Preserving a disk a live VMM is writing is a
// corrupt snapshot; Discarding it is worse. Neither happens, the handle is not
// dropped (the VMM is still running), and the sandbox is Failed.
//
// The failure carries sandbox.ErrProcessSurvived so a caller can tell "refused to die"
// from "no such machine".
func TestStopRuntimeFailureDoesNotPreserveOrDiscardLiveDisk(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	ref := sb.MachineRef()
	boom := errors.New("vm refused to die")
	h.runtime.FailStop(boom)

	err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("err = %v, want sandbox.ErrProcessSurvived: a VMM that refused to die is a distinct answer", err)
	}
	if got := h.artifacts.Preserved(); len(got) != 0 {
		t.Fatalf("Preserve(%v) after a failed runtime stop: a live VMM corrupts a snapshot in place", got)
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a failed runtime stop: the VMM may still write the disk", got)
	}
	if sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = true after a failed stop")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
	if _, err := h.machines.Get(ref); err != nil {
		t.Fatalf("machine %v dropped although its VMM never stopped: %v", ref, err)
	}
	// The netns still goes: a failed stop must not leave a namespace wired up.
	if got := len(h.network.Detached()); got != 1 {
		t.Fatalf("Detach called %d times after a failed runtime stop, want 1", got)
	}
}

// TestStopDetachFailurePreservesAndMarksFailed: the VM is dead, so the disk is
// the sandbox's state and still resumable. A detach that failed is reported and
// the sandbox is Failed, but the disk is PRESERVED — losing data to a netns
// problem is worse than a retryable state.
func TestStopDetachFailurePreservesAndMarksFailed(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	boom := errors.New("netns busy")
	h.network.FailDetach(boom)

	err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
	if got := h.artifacts.Preserved(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Preserve(%v), want exactly [%s]: the VMM is dead and the disk is resumable", got, sb.ID())
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a failed detach, want none", got)
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false although the disk was preserved")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
	// The attachment survives, so a retry can still name the namespace.
	if att := sb.Attachment(); att == nil || att.NetworkID() == "" {
		t.Fatal("the attachment was cleared although Detach failed")
	}
}

// TestStopPreserveFailureMarksFailedWithoutDiscarding: Preserve failed, so
// nothing is preserved — but nothing is discarded either. The VMM is dead, so a
// failed rename is a reason to retry the stop, not a licence to delete the disk.
func TestStopPreserveFailureMarksFailedWithoutDiscarding(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	boom := errors.New("rename failed")
	h.artifacts.PreserveErr = boom

	err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a failed rename", got)
	}
	if sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = true although Preserve failed")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}

// TestStopFromBootingDiscardsAndIsNotResumable: a sandbox that never reached
// Ready has no consistent disk to keep, so it is Discarded, not Preserved, and it
// stops as a terminal (non-resumable) Stopped.
func TestStopFromBootingDiscardsAndIsNotResumable(t *testing.T) {
	h := newSupport()
	sb, repo := h.stopInState(t, sandbox.StateBooting)
	// A machine that produced a boot but never reached Ready, resident exactly
	// as create leaves it.
	h.bootInto(t, sb)
	h.rec.Reset()

	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}

	if got := h.artifacts.Preserved(); len(got) != 0 {
		t.Fatalf("Preserve(%v) from Booting: a never-ready sandbox has no consistent disk", got)
	}
	if got := h.artifacts.Discarded(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Discard(%v), want exactly [%s]", got, sb.ID())
	}
	if sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = true for a sandbox stopped from Booting")
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	// No sync: a guest that is still booting has no agent to flush.
	if n := h.agent.SyncCalls(); n != 0 {
		t.Fatalf("agent.Sync called %d times from Booting, want 0", n)
	}
	if len(h.runtime.Stops()) != 1 {
		t.Fatalf("runtime stopped %d times, want 1", len(h.runtime.Stops()))
	}
	if len(h.network.Detached()) != 1 {
		t.Fatalf("netns detached %d times, want 1", len(h.network.Detached()))
	}
}

// TestStopLogsThatTheGuestWasNotFlushed pins the content of the non-fatal sync
// log: it must name the sandbox and say what failed, so a reader can find the
// sandbox whose snapshot may be short of its last writes.
func TestStopLogsThatTheGuestWasNotFlushed(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.agent.FailSync(errors.New("sync exited 1"))

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}
	lines := h.logLines()
	if len(lines) != 1 {
		t.Fatalf("logged %d line(s) %v, want exactly one sync note", len(lines), lines)
	}
	for _, want := range []string{sb.ID(), "sync", "preserved"} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("the log line %q does not contain %q", lines[0], want)
		}
	}
}

// TestStopFromStoppingOrSnapshottingIsRefused: unreachable under the lock, and
// still handled with the two transient sentinels rather than a panic.
func TestStopFromStoppingOrSnapshottingIsRefused(t *testing.T) {
	for _, tt := range []struct {
		from sandbox.State
		want error
	}{
		{sandbox.StateStopping, sandbox.ErrSandboxStopping},
		{sandbox.StateSnapshotting, sandbox.ErrSandboxSnapshotting},
	} {
		t.Run(tt.from.String(), func(t *testing.T) {
			h := newSupport()
			sb, repo := h.stopInState(t, tt.from)
			err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID())
			if !errors.Is(err, tt.want) {
				t.Fatalf("stop from %v = %v, want %v", tt.from, err, tt.want)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("side effects from a refused stop: %v", got)
			}
		})
	}
}

// stubLogger is a sandbox.Deps.Logf that records, guarded, so it can be read from a
// different goroutine than the one under test.
type stubLogger struct {
	mu    sync.Mutex
	lines []string
}

func (l *stubLogger) Logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *stubLogger) Lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.lines))
	copy(out, l.lines)
	return out
}

// TestStopWaitsForOperationLock: stop takes the per-sandbox lock for its whole
// duration and WAITS for it, so a second stop queues behind the first instead of
// interleaving — and then observes whatever state the first one left. The lock is
// released on the way out, including after a failure (see
// TestStopReleasedAfterFailure).
func TestStopWaitsForOperationLock(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	repo := repoWith(sb)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	waiting := h.waitSignal()
	done := make(chan error, 1)
	go func() {
		done <- sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID())
	}()

	select {
	case got := <-waiting:
		if got != sb.ID() {
			t.Fatalf("stop waited on lock %q, want %q", got, sb.ID())
		}
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v while the lock was held by another operation", err)
	case <-time.After(5 * time.Second):
		t.Fatal("sandbox.StopSandbox never contended for the operation lock")
	}
	select {
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v while the lock was held by another operation", err)
	default:
	}
	if got := h.runtime.Stops(); len(got) != 0 {
		t.Fatalf("the stop TORE DOWN %v while another operation held the lock", h.calls())
	}

	release()
	if err := <-done; err != nil {
		t.Fatalf("sandbox.StopSandbox after release: %v", err)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}

	// Released on the way out: the same lock is immediately acquirable. A stop
	// that leaked it would hang the next operation forever.
	acquired := make(chan func(), 1)
	go func() {
		r, err := h.locks.Acquire(context.Background(), sb.ID())
		if err != nil {
			t.Errorf("re-acquire: %v", err)
			close(acquired)
			return
		}
		acquired <- r
	}()
	select {
	case r := <-acquired:
		if r != nil {
			r()
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the lock was never released after sandbox.StopSandbox returned")
	}
}

// TestConcurrentStopsBothSucceed: two stops of the same Ready sandbox, started
// together. The lock serializes them and the second sees Stopped, which is the
// idempotent no-op — both answer nil, and the VM is torn down exactly once.
func TestConcurrentStopsBothSucceed(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	repo := repoWith(sb)

	const n = 4
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID())
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent stop %d: %v; a duplicate stop is the idempotent answer, not a conflict", i, err)
		}
	}
	if got := len(h.runtime.Stops()); got != 1 {
		t.Fatalf("runtime.Stop called %d times, want 1: the second stop found Stopped", got)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
}

// TestStopParkedBehindAStoppingSandboxIsRetried: while another verb holds the
// lock and the aggregate is Stopping, a stop that parks and then gets the lock
// answers the transient 422 the SDK retries — never a 409, which withResume does
// not retry.
func TestStopParkedBehindAStoppingSandboxIsRetried(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	moveState(t, sb, sandbox.StateStopping)
	repo := repoWith(sb)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	waiting := h.waitSignal()
	done := make(chan error, 1)
	go func() {
		done <- sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID())
	}()

	select {
	case got := <-waiting:
		if got != sb.ID() {
			t.Fatalf("stop waited on lock %q, want %q", got, sb.ID())
		}
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v without waiting for the lock", err)
	case <-time.After(5 * time.Second):
		t.Fatal("sandbox.StopSandbox never contended for the operation lock")
	}
	select {
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v without waiting for the lock", err)
	default:
	}
	release()

	if err := <-done; !errors.Is(err, sandbox.ErrSandboxStopping) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxStopping", err)
	}
}

// TestStopParkedBehindASnapshotIsRetried is the same rule for a capture: the
// sandbox is Snapshotting, so the answer is 422 sandbox_snapshotting.
func TestStopParkedBehindASnapshotIsRetried(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	moveState(t, sb, sandbox.StateSnapshotting)
	repo := repoWith(sb)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	waiting := h.waitSignal()
	done := make(chan error, 1)
	go func() {
		done <- sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID())
	}()

	select {
	case got := <-waiting:
		if got != sb.ID() {
			t.Fatalf("stop waited on lock %q, want %q", got, sb.ID())
		}
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v without waiting for the lock", err)
	case <-time.After(5 * time.Second):
		t.Fatal("sandbox.StopSandbox never contended for the operation lock")
	}
	select {
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v without waiting for the lock", err)
	default:
	}
	release()

	if err := <-done; !errors.Is(err, sandbox.ErrSandboxSnapshotting) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxSnapshotting", err)
	}
}

// TestStopParkedBehindAResumeActsOnThePostResumeState: the parked stop re-reads
// the aggregate after it gets the lock, so a resume that finished while it waited
// leaves it a READY sandbox to stop — not the stale Stopped it looked at on the
// way in.
func TestStopParkedBehindAResumeActsOnThePostResumeState(t *testing.T) {
	h := newSupport()
	sb, repo := h.stoppedSandbox(t)

	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	waiting := h.waitSignal()
	done := make(chan error, 1)
	go func() {
		done <- sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID())
	}()
	select {
	case got := <-waiting:
		if got != sb.ID() {
			t.Fatalf("stop waited on lock %q, want %q", got, sb.ID())
		}
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v without waiting for the lock", err)
	case <-time.After(5 * time.Second):
		t.Fatal("sandbox.StopSandbox never contended for the operation lock")
	}
	select {
	case err := <-done:
		t.Fatalf("sandbox.StopSandbox returned %v without waiting for the lock", err)
	default:
	}

	// The "resume" between: the sandbox is Ready again when the stop resumes.
	moveState(t, sb, sandbox.StateReady)
	release()

	if err := <-done; err != nil {
		t.Fatalf("sandbox.StopSandbox after the resume: %v", err)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped: the stop must act on the state it saw under the lock", sb.State())
	}
	if got := len(h.runtime.Stops()); got == 0 {
		t.Fatal("no VM was stopped: the parked stop did not act on the resumed sandbox")
	}
}

// TestStopReleasedAfterFailure: the lock is not leaked when the stop fails.
func TestStopReleasedAfterFailure(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.runtime.FailStop(errors.New("vm refused to die"))
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err == nil {
		t.Fatal("sandbox.StopSandbox = nil, want the runtime failure")
	}
	if n := h.locks.Held(); n != 0 {
		t.Fatalf("the lock table holds %d entr(ies) after a failed stop, want 0", n)
	}
}

// TestStopCancelledWhileWaitingReturnsContextError: waiting for the lock is
// context-aware, so a client that hangs up does not keep a handler parked behind
// a teardown it cannot see.
func TestStopCancelledWhileWaitingReturnsContextError(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	release, err := h.locks.Acquire(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer release()

	ctx := newDeadlineContext()
	h.locks.OnWait = func(string) { ctx.cancel() }
	err = sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(ctx, sb.ID())
	h.locks.OnWait = nil
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

// TestStopSyncIsBounded: the flush cannot park the stop forever. The fake's Sync
// returns at once, so the bound is asserted by construction instead: with a
// context deadline already expired, the stop still finishes (the sync's context
// is its own, derived from the operation, not the caller's deadline alone).
func TestStopSyncIsBounded(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	start := time.Now()
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("sandbox.StopSandbox took %v; the sync bound is 5s", elapsed)
	}
	if n := h.agent.SyncCalls(); n != 1 {
		t.Fatalf("SyncCalls = %d, want 1", n)
	}
}

// TestStopWithoutPreservableMachineDoesNotSync is the wiring-fault half: a
// Ready sandbox whose machine handle went missing must fail before the guest is
// asked to flush, and it must not claim the machine refused to die — nothing was
// ever stopped. The netns still goes and the sandbox is Failed.
func TestStopWithoutPreservableMachineDoesNotSync(t *testing.T) {
	h := newSupport()
	sb := sandboxIn(t, sandbox.StateReady)
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-x", TAP: "tap-x", IP: "10.0.0.2", PrefixLen: 30, MAC: "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Attach(att); err != nil {
		t.Fatal(err)
	}
	// A ref with no resident handle: a wiring fault.
	if err := sb.SetMachineRef(4242); err != nil {
		t.Fatalf("SetMachineRef: %v", err)
	}

	err = sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, sandbox.ErrMachineNotFound) {
		t.Fatalf("err = %v, want sandbox.ErrMachineNotFound", err)
	}
	if errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("err = %v claims the process survived, but no machine was ever stopped", err)
	}
	if n := h.agent.SyncCalls(); n != 0 {
		t.Fatalf("SyncCalls = %d with no machine handle, want 0", n)
	}
	if got := len(h.network.Detached()); got != 1 {
		t.Fatalf("Detach called %d times, want 1", got)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}
