package launch

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
)

// Launcher launches one VM per call.
//
// It holds its Config and the state of the launches it has witnessed. The state
// exists because the jailer's exit status is the only way to report a failed
// boot promptly: Boot must not wait out its budget for a pid file that will
// never come. It is not a process table — nothing here matches on argv.
type Launcher struct {
	cfg config.Config

	mu      sync.Mutex
	pending map[string]*Watch
}

// New returns a Launcher for cfg. It touches neither the filesystem nor the
// process table.
func New(cfg config.Config) *Launcher {
	return &Launcher{cfg: cfg, pending: map[string]*Watch{}}
}

// SetJailerEnv replaces the extra environment handed to the jailer.
func (l *Launcher) SetJailerEnv(env []string) { l.cfg.JailerEnv = env }

// SetChown replaces the ownership seam for the staged jail.
func (l *Launcher) SetChown(chown func(path string, uid, gid int) error) { l.cfg.Chown = chown }

// SetJailerPath replaces the jailer binary Launch execs.
func (l *Launcher) SetJailerPath(path string) { l.cfg.JailerPath = path }

// SetResourceLimit replaces the --resource-limit value handed to the next
// jailer launch.
func (l *Launcher) SetResourceLimit(limit string) {
	l.mu.Lock()
	l.cfg.ResourceLimit = limit
	l.mu.Unlock()
}

// Launch execs the jailer exactly as run.sh's jailer launch block does.
//
// --netns is passed to the JAILER, not to the VMM: the jailer setns(2)s into the
// namespace before it chroots and execs, so Firecracker is born inside the
// netns and finds the TAP there (run.sh's `--netns` note).
//
// The jailer is NOT waited on. It re-execs, so the process witnessed here is
// short-lived while the VMM keeps running; waiting would either block until the
// VM died or reap the pid the VMM still needs. What is waited on is the pid file.
//
// OWNERSHIP OF THE CHILD. The returned watch is non-nil only when cmd.Start
// succeeded, and from that moment the caller owns the child: it must pass the
// watch to AwaitPidFile, and on any failure either stop it itself or hand it to
// AwaitFailed. On every error path here the child has already been waited for,
// or no child was ever started, and the watch is nil — so a caller that sees an
// error and a nil watch removes the staged jail, and a caller that sees an error
// and a watch must not.
func (l *Launcher) Launch(spec ports.BootSpec) (*Watch, error) {
	l.mu.Lock()
	resourceLimit := l.cfg.ResourceLimit
	l.mu.Unlock()
	cgArgs, err := l.cfg.CgroupArgs(spec)
	if err != nil {
		return nil, err
	}
	argv := []string{
		"--id", spec.SandboxID,
		"--exec-file", l.cfg.ExecPath,
		"--uid", fmt.Sprint(l.cfg.RunUID),
		"--gid", fmt.Sprint(l.cfg.RunGID),
	}
	argv = append(argv, cgArgs...)
	argv = append(argv,
		"--chroot-base-dir", l.cfg.ChrootBase,
		"--netns", filepath.Join(l.cfg.NetNSDir, spec.Network.NetworkID()),
		"--resource-limit", resourceLimit,
		"--",
		"--config-file", "/fc.json",
		"--no-api",
	)
	cmd := exec.Command(l.cfg.JailerPath, argv...)
	cmd.Env = append(os.Environ(), l.cfg.JailerEnv...)
	// A fresh session, because the VMM must not die with the process that
	// launched it (run.sh runs the jailer under setsid).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// stdin closed: with --no-api nothing reads the console from a terminal,
	// and an inherited stdin is a descriptor the VMM would hold forever.
	cmd.Stdin = nil
	// serial.log is created (and truncated) before the VMM starts, the way
	// run.sh's `touch "$JAIL_ROOT/serial.log"` does: the VMM opens serial_out_path to write the guest
	// console, and a missing file would be a boot failure unrelated to anything
	// the caller did.
	//
	// It is truncated HERE rather than in stage() because this is the moment
	// the run begins: a stale console from a previous attempt at the same
	// sandbox id would otherwise be quoted as if the current VMM had written it.
	serialPath := l.cfg.SerialLogPath(spec.SandboxID)
	if err := proc.TruncateForRun(serialPath); err != nil {
		return nil, fmt.Errorf("firecracker: create console log %s: %w", serialPath, err)
	}

	// The jailer's own stderr is where Firecracker's startup failure lands,
	// since the jailer redirects nothing (run.sh's "the jailer redirects nothing" note). It goes to the
	// sandbox directory -- OUTSIDE root/, so it survives independently of the
	// chroot -- and is one of the two paths Boot reports as a console candidate
	// (ConsoleLogPaths), which is how a failed boot can be quoted back.
	stderrPath := l.cfg.StderrLogPath(spec.SandboxID)
	f, err := os.OpenFile(stderrPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("firecracker: open jailer stderr log %s: %w", stderrPath, err)
	}
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		f.Close()
		return nil, fmt.Errorf("firecracker: start jailer %s: %w", l.cfg.JailerPath, err)
	}
	// The parent closes its copy so the child is the only holder; the child
	// keeps writing to the same file.
	if err := f.Close(); err != nil {
		// The child IS running and nothing owns it yet, so it must not be
		// abandoned: a child nobody waits on is a zombie holding its pid, and a
		// jailer that never wrote its pid file would leave a VMM nobody can
		// name.
		closeErr := fmt.Errorf("firecracker: close jailer stderr after start: %w", err)
		if serr := l.reapStarted(spec.SandboxID, cmd); serr != nil {
			// The kill or the reap did not complete. The error names the pid so
			// the process can still be found; Boot removes the staged jail
			// because the watch is nil.
			return nil, errors.Join(closeErr, serr)
		}
		_ = os.Remove(stderrPath)
		return nil, closeErr
	}
	// The process is tracked so Boot can learn its exit status without reading
	// the process table, and because a child that is never waited on becomes a
	// zombie holding its pid. The reaper below is the only Wait: the jailer
	// re-execs, so this process exiting says nothing about the VMM, which is
	// why the machine ref comes from the pid file and not from here.
	//
	// Once Boot has its ref the entry is no longer needed and is dropped, so a
	// long-lived daemon does not accumulate one *exec.Cmd per booted VM.
	w := &Watch{Cmd: cmd, signal: make(chan struct{})}
	l.SetPending(spec.SandboxID, w)
	go l.Reap(w)
	return w, nil
}

// reapStarted stops and reaps a jailer that was started but cannot be handed to
// the caller, and reports what could not be done.
//
// It covers the window between cmd.Start and the watcher being installed: an
// error returned there would otherwise leave a process with no pid file, no
// watch and no owner.
func (l *Launcher) reapStarted(sandboxID string, cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	var errs []error
	if err := proc.Kill(pid, "stop"); err != nil {
		errs = append(errs, err)
	}
	if err := proc.AwaitGone(CleanupContext(context.Background()), pid); err != nil {
		errs = append(errs, fmt.Errorf("%w: jailer pid %d for sandbox %q", err, pid, sandboxID))
	}
	// Wait is what reaps it, and it must run even if the kill failed: the
	// process is this one's child either way.
	_ = cmd.Wait()
	return errors.Join(errs...)
}

// waitForExit waits for the reaper to record w's exit, without calling Wait
// itself: the reaper goroutine is the sole owner of that call, and a second one
// on the same *exec.Cmd is a data race (and a documented misuse).
//
// It returns ctx.Err() if the record does not arrive before the (detached,
// bounded) cleanup context expires, so a process that ignores SIGKILL is reported
// as a survivor rather than blocking forever.
func waitForExit(ctx context.Context, w *Watch) error {
	if exited, _ := w.Status(); exited {
		return nil
	}
	select {
	case <-w.signal:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// readPidFile returns the pid the jailer wrote for sandboxID, if there is one
// that names a positive pid.
func (l *Launcher) readPidFile(sandboxID string) (model.MachineRef, bool) {
	data, err := os.ReadFile(l.cfg.PidFilePath(sandboxID))
	if err != nil {
		return 0, false
	}
	ref, err := config.ParsePid(data)
	if err != nil {
		return 0, false
	}
	return ref, true
}
