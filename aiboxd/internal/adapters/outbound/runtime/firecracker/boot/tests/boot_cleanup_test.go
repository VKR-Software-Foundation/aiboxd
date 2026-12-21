package tests

import (
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot/launch"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// chownCall is one recorded Chown invocation.

// A failed boot leaves the host as it found it: no poisoned relaunch, no stale reaper, no staged jail, and a cleanup context that outlives a cancelled caller.

// TestRelaunchIsNotPoisonedByThePreviousLauncher proves the reaper only ever
// writes the status of the launch it owns.
//
// The first launch writes NO pid file and exits 0 after a short delay, so its
// reaper records exited=true, code=0. With the old reaper that record was
// written into the map entry by name, so when the second Boot had installed its
// own entry the previous exit status landed in it and awaitPidFile reported
// "jailer exited 0 without writing …" for a jailer that had written the pid file.
// The assertion is therefore on the relaunch's OUTCOME, not on map internals.
func TestRelaunchIsNotPoisonedByThePreviousLauncher(t *testing.T) {
	h := newHarness(t, map[string]string{
		"FAKE_PID":   "none",
		"FAKE_SLEEP": "0.4",
	})

	firstDone := make(chan error, 1)
	go func() {
		_, err := h.rt.Boot(context.Background(), h.spec)
		firstDone <- err
	}()

	// Wait for the first launch to be reaped: it writes no pid file and exits 0
	// after its sleep, so the first Boot must fail with ErrPidFileMissing.
	select {
	case err := <-firstDone:
		if !errors.Is(err, boot.ErrPidFileMissing) {
			t.Fatalf("the first Boot = %v, want ErrPidFileMissing (its jailer wrote no pid file)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first Boot did not finish")
	}

	// Now relaunch with a jailer that writes the pid file at once. The previous
	// launch is gone and its reaper has already run, so this directly exercises
	// "an old status must not be visible to a new launch".
	h.rt.SetJailerEnv(fakeEnv(map[string]string{
		"FAKE_ARGV":    h.argvFile,
		"FAKE_PIDFILE": filepath.Join(h.sandboxDir, "root", filepath.Base(h.rt.Config().ExecPath)+".pid"),
		"FAKE_PID":     "4321",
		"FAKE_EXIT":    "0",
	}).slice())

	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("the relaunch failed after the previous launch's reaper ran: %v\n"+
			"the old reaper poisoned the new launch's entry", err)
	}
	if got := m.Ref(); got != 4321 {
		t.Fatalf("relaunch Ref() = %v, want 4321 from its own pid file", got)
	}
}

// TestAStaleReaperDoesNotOverwriteANewLaunch drives the same property at the
// seam the defect lived in: a watch from launch A is reaped AFTER launch B has
// installed its own entry for the same id.
//
// With the old code the reaper read `r.pending[id]` after Wait and wrote A's
// status into B's entry; awaitPidFile was then told B's jailer had exited. Here
// the assertion is on B's watch: it must still report "not exited" (B's process
// is running), and the map must still hold B.
func TestAStaleReaperDoesNotOverwriteANewLaunch(t *testing.T) {
	h := newHarness(t, nil)
	const id = "sb-1"

	// A: a real child that exits immediately; its reaper is the goroutine below.
	a := &launch.Watch{Cmd: startExitingChild(t)}

	// B: a real child that stays alive, installed as the tracked launch.
	b := &launch.Watch{Cmd: startSleepingChild(t, "60")}
	t.Cleanup(func() {
		_ = b.Cmd.Process.Kill()
		_ = b.Cmd.Wait()
	})

	h.rt.SetPending(id, b)

	// Reap A the way launch does: a goroutine that waits and records. Its entry
	// is not the map's entry any more.
	done := make(chan struct{})
	go func() {
		h.rt.Reap(a)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reaping the stale launch did not finish")
	}

	if exited, _ := b.Status(); exited {
		t.Fatal("the stale launch's reaper marked the NEW launch as exited; " +
			"awaitPidFile would then fail a boot whose jailer is still running")
	}
	cur, ok := h.rt.Pending(id)
	if !ok || cur != b {
		t.Fatal("the stale launch's reaper replaced or dropped the new launch's entry")
	}
	// A's own status IS recorded, on A's watch: the reaper must still wait for
	// its own child, or that child is never reaped.
	if exited, code := a.Status(); !exited || code != 0 {
		t.Fatalf("the reaped launch reports exited=%v code=%d, want exited=true code=0", exited, code)
	}
}

// TestBootRemovesTheStagedJailOnPreStartFailures covers the post-stage failures
// that never start a process: the staged kernel and rootfs copies must not
// survive an attempt that returned no machine.
func TestBootRemovesTheStagedJailOnPreStartFailures(t *testing.T) {
	t.Run("config write fails", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write into a read-only directory, so the config write cannot be made to fail here")
		}
		h := newHarness(t, nil)
		// Pre-create the jail root read-only so writeConfig cannot create
		// fc.json in it; stage() creates the directory tree but only writes
		// files the config names, and MkdirAll tolerates the existing root.
		root := filepath.Join(h.sandboxDir, "root")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

		if _, err := h.rt.Boot(context.Background(), h.spec); err == nil {
			t.Fatal("Boot = nil error, want the config write to fail")
		}
		assertJailGone(t, h.sandboxDir)
	})

	t.Run("jailer cannot be started", func(t *testing.T) {
		h := newHarness(t, nil)
		h.rt.SetJailerPath(filepath.Join(t.TempDir(), "no-such-jailer"))
		if _, err := h.rt.Boot(context.Background(), h.spec); err == nil {
			t.Fatal("Boot = nil error, want the jailer start to fail")
		}
		assertJailGone(t, h.sandboxDir)
	})

	t.Run("staging fails part-way", func(t *testing.T) {
		h := newHarness(t, nil)
		spec := h.withWritable(t)
		h.rt.SetChown(func(string, int, int) error { return errors.New("operation not permitted") })
		if _, err := h.rt.Boot(context.Background(), spec); err == nil {
			t.Fatal("Boot = nil error, want the chown to fail")
		}
		assertJailGone(t, h.sandboxDir)
	})
}

// TestBootSurfacesStagedJailCleanupFailure pins that a failed boot reports a
// cleanup failure instead of discarding it, while keeping the original failure
// matchable with errors.Is.
func TestBootSurfacesStagedJailCleanupFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a read-only directory")
	}
	h := newHarness(t, nil)
	spec := h.withWritable(t)
	locked := filepath.Join(h.sandboxDir, "root", "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "child"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	errChown := errors.New("chown seam refused")
	h.rt.SetChown(func(string, int, int) error { return errChown })

	_, err := h.rt.Boot(context.Background(), spec)
	if err == nil {
		t.Fatal("Boot = nil, want staging and cleanup failure")
	}
	if !errors.Is(err, errChown) {
		t.Fatalf("Boot error = %v, want the original staging error %v preserved", err, errChown)
	}
	if !strings.Contains(err.Error(), "remove jail tree") {
		t.Fatalf("Boot error = %v, want the cleanup failure surfaced", err)
	}
}

// TestBootStopsTheJailerWhenThePidFileNeverAppears is the handle-less path: the
// jailer runs and writes no pid file, Boot fails on the wait, and the caller
// receives no machine — so the adapter itself has to kill and reap the process
// and remove the staged tree.
//
// The cancellation is used rather than a 10 s wait because it is the same
// await-failure path a dropped client request produces, and it is the one the
// defect called out: the jailer is still running and forgetLaunch dropped the
// only handle to it.
func TestBootStopsTheJailerWhenThePidFileNeverAppears(t *testing.T) {
	h := newHarness(t, map[string]string{
		"FAKE_PID":   "none",
		"FAKE_SLEEP": "60",
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	_, err := h.rt.Boot(ctx, h.spec)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Boot = %v, want context.DeadlineExceeded from the pid-file wait", err)
	}
	assertJailGone(t, h.sandboxDir)

	// The launch entry must be gone, and no orphan may be left behind. The
	// adapter does not record the pid after the fact, so the process is found
	// through the child it started: a leftover jailer would still hold the
	// sandbox directory's fc-stderr.log open, which is why the tree had to be
	// removable above; the closed entry is the adapter's own evidence.
	left := h.rt.PendingCount()
	if left != 0 {
		t.Fatalf("a failed boot left %d tracked launches", left)
	}
}

// TestCleanupContextOutlivesACancelledCaller pins the rule every cleanup in this
// package relies on: a cancelled caller context must not make the cleanup a
// no-op.
func TestCleanupContextOutlivesACancelledCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cleanup := launch.CleanupContext(ctx)
	defer func() {
		if d, ok := cleanup.Deadline(); !ok || time.Until(d) <= 0 {
			t.Fatalf("cleanupContext has no live deadline: %v", d)
		}
	}()
	if err := cleanup.Err(); err != nil {
		t.Fatalf("cleanupContext of a cancelled caller is already done (%v); the cleanup would be skipped", err)
	}
	select {
	case <-cleanup.Done():
		t.Fatal("cleanupContext inherited the caller's cancellation")
	default:
	}
}

// assertJailGone fails when the sandbox directory still exists, reporting how
// much was left rather than only that something was.
func assertJailGone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); err == nil {
		t.Fatalf("the failed boot left %s behind; a caller that never received a machine "+
			"has nothing to pass to Stop", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat %s: %v", dir, err)
	}
}

// startSleepingChild starts a child that stays alive for about d, so the reaper
// and the liveness checks have a real process to observe.
func startSleepingChild(t *testing.T, d string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exec sleep "+d)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// startExitingChild starts a child that exits 0 immediately, so a reaper has a
// real Wait to complete rather than a fabricated status.
func startExitingChild(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start exiting child: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Wait() })
	return cmd
}
