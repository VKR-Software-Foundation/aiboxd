package launch

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
)

// CleanupContext returns ctx without its cancellation, bounded by
// cleanupBudget.
//
// Cleanup must not be skipped because the caller gave up: a create whose
// request context was cancelled has still staged a jail and may have started a
// process, and neither goes away by being ignored. Kept as a function so a test
// can observe the bound without sleeping for it.
func CleanupContext(ctx context.Context) context.Context {
	d, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
	_ = cancel // the deadline bounds it; the timer is released when d is done
	return d
}

// cleanupBudget bounds every cleanup that runs on a context the caller may
// already have cancelled: stop's kill(syscall.Kill) is instantaneous, and the
// only wait it covers is for the kernel to reap a SIGKILL. Thirty seconds is far
// past that, and small enough that a wedged process fails the cleanup instead of
// hanging a daemon shutdown.
const cleanupBudget = 30 * time.Second

// kill signals pid and maps "already gone" to success.
//
// It is the launch path's own copy of the rule Stop applies: a child that
// exited between the decision and the signal is nothing to clean up.
func kill(pid int) error {
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return fmt.Errorf("firecracker: stop pid %d: %w", pid, err)
}

// awaitGone waits for pid to stop running.
//
// Two conditions end the wait, and both mean "dead for cleanup's purposes":
//
//   - ESRCH: the pid no longer exists at all;
//   - a zombie: the process has exited and only reaping is outstanding. Reaping
//     is the parent's job — the jailer in production, the test in a test — and
//     waiting for it would make liveness depend on a process this one does not
//     own.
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
			return fmt.Errorf("%w: pid %d still running after %v", config.ErrProcessSurvived, pid, killGracePeriod)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// killGracePeriod bounds how long a cleanup waits for the signal to take effect
// before deciding the process survived. SIGKILL has no handler, so this is
// waiting for the kernel to reap, not for the process to cooperate.
var killGracePeriod = 2 * time.Second

// killPollEvery is how often a cleanup re-checks liveness during the grace
// period.
var killPollEvery = 5 * time.Millisecond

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

// TruncateForRun creates path if absent and empties it, so a run starts with a
// log that only contains what this run wrote.
func TruncateForRun(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// RemoveJailTree deletes the per-sandbox jail directory. A directory that is
// already gone is success, so Stop stays idempotent.
//
// It removes the SANDBOX directory (<ChrootBase>/<exec-basename>/<id>), not just
// its root, because that is the level holding the ~196 MiB kernel and rootfs
// copies as well as the pid file — the bulk of what leaked.
func RemoveJailTree(dir string) error {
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
