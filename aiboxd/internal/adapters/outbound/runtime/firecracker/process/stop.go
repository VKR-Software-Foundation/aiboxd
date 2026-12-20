// Package process is Stop and Diagnose: what the adapter does to a machine it
// already booted.
//
// It owns the liveness rule (a signal-0 probe plus a /proc/<pid>/status state
// read, never a process-table match) and the evidence rule (a tree whose process
// would not die is kept, because it is what explains why). The launch path's own
// copy of the same rules lives in boot, so neither component has to import the
// other for them.
package process

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

// Controller stops and diagnoses machines over one config, for the layout (the
// jail directory) it staged.
type Controller struct {
	cfg config.Config
}

// New returns a Controller for cfg. It touches nothing at construction: a
// controller is the adapter's handle to machines, not a machine itself.
func New(cfg config.Config) *Controller { return &Controller{cfg: cfg} }

// ErrMachineNotOurs is returned by Stop for a handle this adapter did not boot.
//
// It is checked rather than assumed: a foreign handle means the composition root
// wired two runtimes together, and silently reporting success would leave a VM
// running that nobody can find again.
var ErrMachineNotOurs = errors.New("firecracker: machine was not booted by this runtime")

// ErrProcessSurvived is re-exported for callers of this package; it lives in
// config because the boot path refuses with it too.
var ErrProcessSurvived = config.ErrProcessSurvived

// killGracePeriod bounds how long Stop waits for the signal to take effect
// before deciding the process survived. SIGKILL has no handler, so this is
// waiting for the kernel to reap, not for the process to cooperate.
var killGracePeriod = 2 * time.Second

// killPollEvery is how often Stop re-checks liveness during the grace period.
var killPollEvery = 5 * time.Millisecond

// Stop implements sandbox.Runtime.
//
// THE ORDER IS THE CONTRACT, in four steps:
//
//  1. Refuse a handle this adapter did not boot.
//  2. Signal the pid from the handle's Ref — from the jailer's pid file, never
//     from a process-table match — and treat ESRCH as already gone.
//  3. Confirm the pid is gone. Only then is the jail tree removed.
//  4. Remove the jail tree.
//
// Step 2 must not delete anything and step 3 must pass before step 4 runs: a
// kill that fails leaves the jail tree in place, because the tree is the
// evidence. Removing it after a failed kill would delete the staged fc.json and
// the fc-stderr.log that explain the failure, and the running VMM's rootfs would
// be unlinked out from under it.
//
// A VM that already exited is success: ESRCH at step 2 means gone, so step 3
// passes trivially and step 4 still cleans up. That is the property that keeps
// Stop idempotent — the second call finds ESRCH and an absent tree, and removes
// nothing further.
func (c *Controller) Stop(ctx context.Context, m ports.Machine) error {
	if m == nil {
		return fmt.Errorf("%w: nil machine", config.ErrInvalidRef)
	}
	ref := m.Ref()
	pid := int(ref)
	if pid <= 0 {
		return fmt.Errorf("%w: %d", config.ErrInvalidRef, ref)
	}
	// The jail directory is the runtime's own field. A handle from another
	// runtime is a wiring bug, not something to guess a path for.
	fm, ok := m.(*boot.Machine)
	if !ok {
		return fmt.Errorf("%w: %T", ErrMachineNotOurs, m)
	}

	if err := kill(pid); err != nil {
		// Nothing was removed and nothing will be: step 3 never ran.
		return err
	}

	if err := awaitGone(ctx, pid); err != nil {
		// The process outlived the signal. Keep the tree: it is the evidence.
		return fmt.Errorf("%w: pid %d (jail %s kept for diagnosis)", err, pid, fm.JailDir())
	}

	if err := removeJailTree(fm.JailDir()); err != nil {
		return err
	}
	return nil
}

// kill signals pid and maps "already gone" to success.
func kill(pid int) error {
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
		// Already exited: a stop of a dead VM is a success, by contract.
		return nil
	}
	return fmt.Errorf("firecracker: stop pid %d: %w", pid, err)
}

// awaitGone waits for pid to stop running.
//
// Two conditions end the wait, and both mean "dead for Stop's purposes":
//
//   - ESRCH: the pid no longer exists at all;
//   - a zombie: the process has exited and only reaping is outstanding. Reaping
//     is the parent's job — the jailer in production, the test in a test — and
//     waiting for it would make Stop's liveness depend on a process it does not
//     own, and would hang whenever that parent is the one being torn down.
//
// A zombie is read from /proc/<pid>/status "State:". That is LIVENESS, never
// identity: no argv, comm or pid-file content is consulted, so this is not the
// process-table match constraint 1 forbids.
//
// There is a real race here that this loop tolerates rather than pretends away:
// for a few hundred microseconds after SIGKILL the task can still report "R
// (running)" while the signal is already pending, so a single sample is not
// evidence of survival. Only the deadline is — hence the loop sample below is
// the last one, and it is taken after the grace period, by which time a
// SIGKILLed process can only be gone or a zombie.
func awaitGone(ctx context.Context, pid int) error {
	deadline := time.Now().Add(killGracePeriod)
	tick := time.NewTicker(killPollEvery)
	defer tick.Stop()
	for {
		if !processExists(pid) || isZombie(pid) {
			return nil
		}
		if time.Now().After(deadline) {
			// Last word: decide on a fresh sample, not the stale one that
			// started this iteration.
			if !processExists(pid) || isZombie(pid) {
				return nil
			}
			return fmt.Errorf("%w: pid %d still running after %v", ErrProcessSurvived, pid, killGracePeriod)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// processExists reports whether pid is signalable.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	// EPERM means it exists but belongs to another uid, which is not gone.
	return err == nil || errors.Is(err, syscall.EPERM)
}

// isZombie reports whether pid has exited and is awaiting reaping, read from
// /proc/<pid>/status. It is liveness only, never identity: no argv or command
// name is inspected, so this cannot become the process-table match that
// constraint 1 forbids.
func isZombie(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		// The process is gone: treat a missing status file as gone.
		return true
	}
	const key = "State:"
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, key) {
			continue
		}
		state := strings.Fields(strings.TrimSpace(line[len(key):]))
		if len(state) == 0 {
			return false
		}
		// status(5) prints "State:<TAB>Z (zombie)" / "X (dead)". The letter is
		// the field, not the whole value; comparing the untokenised remainder
		// to "Z" never matches, which made every zombie look alive.
		return state[0] == "Z" || state[0] == "X"
	}
	return false
}

// removeJailTree deletes the per-sandbox jail directory. A directory that is
// already gone is success, so Stop stays idempotent.
//
// It removes the SANDBOX directory (<ChrootBase>/<exec-basename>/<id>), not just
// its root, because that is the level holding the ~196 MiB kernel and rootfs
// copies as well as the pid file — the bulk of what leaked.
func removeJailTree(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("firecracker: remove jail tree %s: %w", dir, err)
	}
	// RemoveAll is quiet about a path it could not make progress on only in
	// some cases; confirm rather than assume, because a silent leak here is the
	// exact bug this exists to fix.
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("firecracker: jail tree %s still exists after removal", dir)
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("firecracker: jail tree %s: %w", dir, err)
	}
	return nil
}
