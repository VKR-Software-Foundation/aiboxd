// Package proc holds the firecracker adapter's shared process, jail-tree and
// log helpers: the liveness rule, the SIGKILL-and-wait cleanup, the tree
// removal and the bounded log tail that boot, process and sweep all apply.
//
// The liveness rule is one signal-0 probe plus a /proc/<pid>/status state read,
// never a process-table match, and keeping it here means no component can drift
// from the others.
package proc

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

// Kill signals pid and maps "already gone" to success.
//
// label names the operation in the failure message ("stop", "sweep: kill"), so
// each caller keeps its own error text while sharing the signal rule: a child
// that exited between the decision and the signal is nothing to clean up.
func Kill(pid int, label string) error {
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return fmt.Errorf("firecracker: %s pid %d: %w", label, pid, err)
}

// AwaitGone waits for pid to stop running.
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
func AwaitGone(ctx context.Context, pid int) error {
	deadline := time.Now().Add(killGracePeriod)
	tick := time.NewTicker(killPollEvery)
	defer tick.Stop()
	for {
		if !ProcessExists(pid) || IsZombie(pid) {
			return nil
		}
		if time.Now().After(deadline) {
			// Last word: decide on a fresh sample, not the stale one that
			// started this iteration.
			if !ProcessExists(pid) || IsZombie(pid) {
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

// ProcessExists reports whether pid is signalable. EPERM means it exists under
// another uid, which is not gone.
func ProcessExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// IsZombie reports whether pid has exited and awaits reaping, read from
// /proc/<pid>/status. It is liveness only, never identity: no argv or command
// name is inspected, so this cannot become the process-table match that
// constraint 1 forbids.
func IsZombie(pid int) bool {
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
