package launch

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Watch is one witnessed jailer launch.
//
// It is shared between the goroutine that owns the launch and the one waiting
// for its outcome, and its status fields have their OWN mutex (Status,
// MarkExited): the reaper must not hold Launcher.mu while it blocks in Wait, and
// Boot's waiter reads the status through the watch even after the map entry was
// dropped. *exec.Cmd.ProcessState is written by Wait under this mutex so it is
// never read concurrently.
//
// The identity of an entry is checked by POINTER, never by name. A second Boot
// for the same sandbox id replaces the map entry, and the first launch's waiter
// must then leave the map alone: writing its own exit status into the second
// entry is how a relaunch gets poisoned.
type Watch struct {
	Cmd    *exec.Cmd
	mux    sync.Mutex
	exited bool
	code   int
	// signal is closed once the exit status is recorded, so a cleanup that has
	// to wait for the reaper (the close-after-start failure) can do so without
	// polling.
	signal chan struct{}
}

// Status reports the reaped exit status of this launch.
func (w *Watch) Status() (exited bool, code int) {
	w.mux.Lock()
	defer w.mux.Unlock()
	return w.exited, w.code
}

// MarkExited records the exit status, and releases anything waiting on signal.
// The signal is closed outside the mutex; close(signal) is guarded by the
// exited flag being false beforehand, which the mutex makes atomic.
func (w *Watch) MarkExited(code int) {
	w.mux.Lock()
	first := !w.exited
	w.exited, w.code = true, code
	sig := w.signal
	w.mux.Unlock()
	if first && sig != nil {
		close(sig)
	}
}

// Pid is the launch's own process id, or 0 when it was never started.
func (w *Watch) Pid() int {
	if w == nil || w.Cmd == nil || w.Cmd.Process == nil {
		return 0
	}
	return w.Cmd.Process.Pid
}

// Reap waits for the jailer and records its exit status on its watch.
//
// It is the ONLY caller of cmd.Wait: Boot's cleanup kills the process and then
// waits for this goroutine to record the status (waitForExit), rather than
// calling Wait a second time, which the runtime forbids on one *exec.Cmd.
//
// The status is recorded on w and nowhere else. The map is not written here: a
// relaunch of the same sandbox id installs a new entry, so an old launch must
// neither write its exit status into that new entry — which would make the new
// boot report a jailer exit that never happened — nor re-insert the entry
// ForgetLaunch deleted, which would leak it for the life of the daemon.
func (l *Launcher) Reap(w *Watch) {
	_ = w.Cmd.Wait()
	w.MarkExited(w.Cmd.ProcessState.ExitCode())
}

// ForgetLaunch drops the tracked jailer once Boot is done with it.
//
// Only an entry that is still w is deleted. A relaunch may already have replaced
// it, and deleting the new launch's entry would take away the only record of a
// child that is still running.
func (l *Launcher) ForgetLaunch(sandboxID string, w *Watch) {
	l.mu.Lock()
	if cur, ok := l.pending[sandboxID]; ok && cur == w {
		delete(l.pending, sandboxID)
	}
	l.mu.Unlock()
}

// SetPending installs w as the tracked launch for id.
func (l *Launcher) SetPending(id string, w *Watch) {
	l.mu.Lock()
	l.pending[id] = w
	l.mu.Unlock()
}

// Pending returns the tracked launch for id, if any.
func (l *Launcher) Pending(id string) (*Watch, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.pending[id]
	return w, ok
}

// PendingCount is the number of launches currently tracked.
func (l *Launcher) PendingCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pending)
}

// WaitOptions tunes the pid-file wait. The zero value selects the production
// defaults (DefaultPidWaitBudget and DefaultPidPollInterval); callers may
// shorten the budget or poll interval (the boot tests do) without changing the
// defaults Boot uses.
type WaitOptions struct {
	// Budget bounds how long AwaitPidFile waits for the jailer to write its
	// pid file. Zero uses DefaultPidWaitBudget.
	Budget time.Duration
	// PollInterval is how often AwaitPidFile re-reads the pid file. Zero uses
	// DefaultPidPollInterval.
	PollInterval time.Duration
}

const (
	// DefaultPidWaitBudget bounds how long Boot waits for the jailer to write
	// its pid file. The jailer re-execs, so the witnessed process exits while
	// the VMM keeps running; the pid file is what survives. The demo waited 10s
	// for the socket (run.sh's vsock-socket poll); the pid file appears before
	// the socket, so the same budget is generous rather than tight.
	DefaultPidWaitBudget = 10 * time.Second
	// DefaultPidPollInterval is how often Boot looks for the jailer's pid file
	// while waiting for it.
	DefaultPidPollInterval = 5 * time.Millisecond
)

// AwaitPidFile polls for the jailer's pid file and returns the pid it names.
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
//
// A zero-value WaitOptions uses the production defaults.
func (l *Launcher) AwaitPidFile(ctx context.Context, sandboxID string, w *Watch, opt WaitOptions) (model.MachineRef, error) {
	budget := opt.Budget
	if budget <= 0 {
		budget = DefaultPidWaitBudget
	}
	poll := opt.PollInterval
	if poll <= 0 {
		poll = DefaultPidPollInterval
	}
	path := l.cfg.PidFilePath(sandboxID)
	deadline := time.Now().Add(budget)
	tick := time.NewTicker(poll)
	defer tick.Stop()
	emptyObserved := false
	for {
		if data, err := os.ReadFile(path); err == nil {
			// An empty or whitespace-only file is transient: a writer that
			// creates then fills the file can be observed mid-write, so keep
			// polling until it is completed or the deadline/jailer-exit says
			// otherwise. Non-empty garbage is still an immediate failure.
			if strings.TrimSpace(string(data)) != "" {
				ref, perr := config.ParsePid(data)
				if perr != nil {
					return 0, fmt.Errorf("%w: %s", perr, path)
				}
				return ref, nil
			}
			emptyObserved = true
		} else if errors.Is(err, os.ErrNotExist) {
			emptyObserved = false
		} else {
			// A permission or I/O failure is not a missing file: retrying
			// cannot turn it into a pid, so surface it immediately instead of
			// waiting out the budget as if the file were absent.
			return 0, fmt.Errorf("%w: read %s: %w", config.ErrPidFileMissing, path, err)
		}
		if exitErr := l.JailerExited(sandboxID, w); exitErr != nil {
			return 0, exitErr
		}
		if time.Now().After(deadline) {
			if emptyObserved {
				return 0, fmt.Errorf("%w: %s exists but is empty after %v",
					config.ErrPidFileMissing, path, budget)
			}
			return 0, fmt.Errorf("%w: %s did not appear within %v", config.ErrPidFileMissing, path, budget)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-tick.C:
		}
	}
}

// JailerExited reports the jailer's exit if it has already failed, reading the
// stderr it wrote. A jailer that exited 0 without a pid file is reported as a
// missing pid file, not as a crash: it did not claim to have started anything.
//
// The status is the one the reaper recorded for the *exec.Cmd Boot started,
// never a scan of the process table, and it is read from THE launch's watch: an
// entry another boot installed for the same id says nothing about this one.
func (l *Launcher) JailerExited(sandboxID string, w *Watch) error {
	exited, code := w.Status()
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
			config.ErrPidFileMissing, sandboxID, l.cfg.PidFilePath(sandboxID))
	}
	stderr, _ := os.ReadFile(l.cfg.StderrLogPath(sandboxID))
	return &config.JailerExitError{
		Code:   code,
		Stderr: strings.TrimSpace(string(stderr)),
		// The bounded tails are what make this failure explain itself: the
		// sandbox directory that holds them is deleted by create's
		// compensation (domain/sandbox/usecase/create_compensate.go), so anything not quoted here is
		// gone by the time an operator looks.
		Diagnosis: bootDiagnosis(l.cfg.StderrLogPath(sandboxID), l.cfg.SerialLogPath(sandboxID)),
	}
}

// AwaitFailed is Boot's cleanup for a launch that never produced a pid file.
//
// The caller has no machine handle — that is the point of the failure — so
// nothing outside this call can stop the process or remove the staged tree.
// What happens depends on what is still running:
//
//   - the jailer was reaped and wrote no pid: nothing is running; the tree goes
//     and the original error is returned;
//   - a pid file appeared after all: that pid is the process the jailer started
//     (it writes the file before it execs the VMM), so it is killed and awaited
//     the way Stop does, before the tree goes;
//   - the jailer is still running, whether or not the pid file is there: it is
//     SIGKILLed and reaped by the one Wait that owns it (the reaper goroutine),
//     and then the tree goes;
//   - a process survives, or a pid cannot be signalled: the tree is KEPT, the
//     way Stop keeps it, and the error names the pid and the directory that
//     survived.
func (l *Launcher) AwaitFailed(ctx context.Context, sandboxID string, w *Watch, cause error) error {
	dir := l.cfg.SandboxDir(sandboxID)

	var survivors []error
	// An orphaned VMM is stopped first: its pid is the only handle that exists
	// once the jailer is gone.
	if ref, ok := l.readPidFile(sandboxID); ok {
		pid := int(ref)
		if pid == w.Pid() {
			// The jailer turned itself into the VMM (or wrote its own pid): the
			// reaper already owns this child's Wait, so it is killed and the
			// reaper's result awaited rather than waited on twice.
			if err := proc.Kill(w.Pid(), "stop"); err != nil {
				survivors = append(survivors, err)
			}
			if err := waitForExit(CleanupContext(ctx), w); err != nil {
				survivors = append(survivors, fmt.Errorf("pid %d: %w", pid, err))
			}
		} else if err := proc.Kill(pid, "stop"); err != nil {
			survivors = append(survivors, err)
		} else if err := proc.AwaitGone(CleanupContext(ctx), pid); err != nil {
			survivors = append(survivors, fmt.Errorf("pid %d: %w", pid, err))
		}
	}
	// Then the jailer, if it is still running.
	if exited, _ := w.Status(); !exited && w.Pid() != 0 {
		if err := proc.Kill(w.Pid(), "stop"); err != nil {
			survivors = append(survivors, err)
		}
		if err := waitForExit(CleanupContext(ctx), w); err != nil {
			survivors = append(survivors, err)
		}
	}
	if len(survivors) > 0 {
		return fmt.Errorf("%w; the boot jail %s is kept because %s", cause, dir,
			errors.Join(survivors...))
	}
	// The jailer's stderr and the guest console are quoted in the error
	// (bootDiagnosis / JailerExitError), so removing the staged ~196 MiB of
	// kernel and rootfs does not also remove the explanation.
	if err := proc.RemoveJailTree(dir); err != nil {
		return errors.Join(cause, err)
	}
	// The VMM is gone and the tree is removed; a leaf cgroup the jailer created
	// before failing is cleaned too. A cleanup failure here is non-fatal and
	// must not hide the original boot error.
	_ = proc.RemoveCgroup(l.cfg, sandboxID)
	return cause
}

// bootDiagnosis is what a FAILED boot appends to its error: the stderr the
// jailer and the VMM wrote, and the guest console if the VMM got far enough to
// write one.
//
// It takes host paths rather than a machine because at that point there is no
// machine: Boot never got a ref, and the whole point is that the operator must
// not need one.
func bootDiagnosis(stderrPath, serialPath string) string {
	var parts []string
	if tail := proc.LogTail(stderrPath); tail != "" {
		parts = append(parts, tail)
	}
	if tail := proc.LogTail(serialPath); tail != "" {
		parts = append(parts, tail)
	}
	return strings.Join(parts, "\n")
}
