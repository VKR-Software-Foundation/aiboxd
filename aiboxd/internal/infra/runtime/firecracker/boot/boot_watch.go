package boot

import (
	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/infra/runtime/firecracker/config"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// launchWatch is one witnessed jailer launch.
//
// It is shared between the goroutine that owns the launch and the one waiting
// for its outcome, and its status fields have their OWN mutex (status,
// markExited): the reaper must not hold Booter.mu while it blocks in Wait, and
// Boot's waiter reads the status through the watch even after the map entry was
// dropped. *exec.Cmd.ProcessState is written by Wait under this mutex so it is
// never read concurrently.
//
// The identity of an entry is checked by POINTER, never by name. A second Boot
// for the same sandbox id replaces the map entry, and the first launch's waiter
// must then leave the map alone: writing its own exit status into the second
// entry is how a relaunch gets poisoned.
type launchWatch struct {
	cmd    *exec.Cmd
	mux    sync.Mutex
	exited bool
	code   int
	// signal is closed once the exit status is recorded, so a cleanup that has
	// to wait for the reaper (the close-after-start failure) can do so without
	// polling.
	signal chan struct{}
}

// status reports the reaped exit status of this launch.
func (w *launchWatch) status() (exited bool, code int) {
	w.mux.Lock()
	defer w.mux.Unlock()
	return w.exited, w.code
}

// markExited records the exit status, and releases anything waiting on signal.
// The signal is closed outside the mutex; close(signal) is guarded by the
// exited flag being false beforehand, which the mutex makes atomic.
func (w *launchWatch) markExited(code int) {
	w.mux.Lock()
	first := !w.exited
	w.exited, w.code = true, code
	sig := w.signal
	w.mux.Unlock()
	if first && sig != nil {
		close(sig)
	}
}

// pid is the launch's own process id, or 0 when it was never started.
func (w *launchWatch) pid() int {
	if w == nil || w.cmd == nil || w.cmd.Process == nil {
		return 0
	}
	return w.cmd.Process.Pid
}

// reap waits for the jailer and records its exit status on its watch.
//
// It is the ONLY caller of cmd.Wait: Boot's cleanup kills the process and then
// waits for this goroutine to record the status (waitForExit), rather than
// calling Wait a second time, which the runtime forbids on one *exec.Cmd.
//
// The status is recorded on w and nowhere else. The map is not written here: a
// relaunch of the same sandbox id installs a new entry, so an old launch must
// neither write its exit status into that new entry — which would make the new
// boot report a jailer exit that never happened — nor re-insert the entry
// forgetLaunch deleted, which would leak it for the life of the daemon.
func (b *Booter) reap(w *launchWatch) {
	_ = w.cmd.Wait()
	w.markExited(w.cmd.ProcessState.ExitCode())
}

// forgetLaunch drops the tracked jailer once Boot is done with it.
//
// Only an entry that is still w is deleted. A relaunch may already have replaced
// it, and deleting the new launch's entry would take away the only record of a
// child that is still running.
func (b *Booter) forgetLaunch(sandboxID string, w *launchWatch) {
	b.mu.Lock()
	if cur, ok := b.pending[sandboxID]; ok && cur == w {
		delete(b.pending, sandboxID)
	}
	b.mu.Unlock()
}

// awaitPidFile polls for the jailer's pid file and returns the pid it names.
//
// This is the ONLY source of a machine ref (README constraint 1). The jailer
// parent's argv contains every post-`--` argument, so a process-table match
// finds the parent as readily as the child and can return several pids; the
// file the jailer itself wrote is the only value that names the child.
//
// If the jailer exits before the file appears, Boot fails with the exit code and
// the tail of its stderr instead of waiting out the budget.
//
// The watch, not the sandbox id, names the launch being waited on: two boots of
// one id must not answer for each other's process.
func (b *Booter) awaitPidFile(ctx context.Context, sandboxID string, w *launchWatch) (model.MachineRef, error) {
	path := b.cfg.PidFilePath(sandboxID)
	deadline := time.Now().Add(jailerWaitBudgetDuration())
	tick := time.NewTicker(pidPollInterval)
	defer tick.Stop()
	for {
		if data, err := os.ReadFile(path); err == nil {
			ref, perr := config.ParsePid(data)
			if perr != nil {
				return 0, fmt.Errorf("%w: %s", perr, path)
			}
			return ref, nil
		}
		if exitErr := b.jailerExited(sandboxID, w); exitErr != nil {
			return 0, exitErr
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%w: %s did not appear within %v", config.ErrPidFileMissing, path, jailerWaitBudgetDuration())
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-tick.C:
		}
	}
}

// jailerExited reports the jailer's exit if it has already failed, reading the
// stderr it wrote. A jailer that exited 0 without a pid file is reported as a
// missing pid file, not as a crash: it did not claim to have started anything.
//
// The status is the one the reaper recorded for the *exec.Cmd Boot started,
// never a scan of the process table, and it is read from THE launch's watch: an
// entry another boot installed for the same id says nothing about this one.
func (b *Booter) jailerExited(sandboxID string, w *launchWatch) error {
	exited, code := w.status()
	if !exited {
		// The jailer is still running, or its exit has not been reaped yet; in
		// either case it may still write the pid file.
		return nil
	}
	if code == 0 {
		// Exited cleanly with no pid file. This is reported immediately rather
		// than waited out: the statement is positively "the jailer finished and
		// wrote nothing", not "nothing appeared within the budget".
		return fmt.Errorf("%w: jailer for %q exited 0 without writing %s",
			config.ErrPidFileMissing, sandboxID, b.cfg.PidFilePath(sandboxID))
	}
	stderr, _ := os.ReadFile(b.cfg.StderrLogPath(sandboxID))
	return &config.JailerExitError{
		Code:   code,
		Stderr: strings.TrimSpace(string(stderr)),
		// The bounded tails are what make this failure explain itself: the
		// sandbox directory that holds them is deleted by create's
		// compensation (app/stop.go:185-201), so anything not quoted here is
		// gone by the time an operator looks.
		Diagnosis: bootDiagnosis(b.cfg.StderrLogPath(sandboxID), b.cfg.SerialLogPath(sandboxID)),
	}
}

// pidPollInterval is how often Boot looks for the pid file. It is a variable
// only so a test can shorten it; production uses the constant.
var pidPollInterval = 5 * time.Millisecond

// jailerWaitBudget bounds how long Boot waits for the jailer to write its pid
// file. The jailer re-execs, so the witnessed process exits while the VMM keeps
// running; the pid file is what survives. The demo waited 10s for the socket
// (run.sh:584-587); the pid file appears before the socket, so the same budget
// is generous rather than tight.
const jailerWaitBudget = "10s"

// jailerWaitBudgetDuration is jailerWaitBudget as a duration.
func jailerWaitBudgetDuration() time.Duration {
	d, err := time.ParseDuration(jailerWaitBudget)
	if err != nil {
		panic("firecracker: bad jailerWaitBudget: " + err.Error())
	}
	return d
}

// cleanupContext returns ctx without its cancellation, bounded by
// cleanupBudget.
//
// Cleanup must not be skipped because the caller gave up: a create whose
// request context was cancelled has still staged a jail and may have started a
// process, and neither goes away by being ignored. Kept as a function so a test
// can observe the bound without sleeping for it.
func cleanupContext(ctx context.Context) context.Context {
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
