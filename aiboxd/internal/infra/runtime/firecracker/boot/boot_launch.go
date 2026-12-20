package boot

import (
	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
	"aiboxd/internal/infra/runtime/firecracker/config"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// launch execs the jailer exactly as run.sh:568-579 does.
//
// --netns is passed to the JAILER, not to the VMM: the jailer setns(2)s into the
// namespace before it chroots and execs, so Firecracker is born inside the
// netns and finds the TAP there (run.sh:552-555).
//
// The jailer is NOT waited on. It re-execs, so the process witnessed here is
// short-lived while the VMM keeps running; waiting would either block until the
// VM died or reap the pid the VMM still needs. What is waited on is the pid file.
//
// OWNERSHIP OF THE CHILD. The returned watch is non-nil only when cmd.Start
// succeeded, and from that moment the caller owns the child: it must pass the
// watch to awaitPidFile, and on any failure either stop it itself or hand it to
// awaitFailed. On every error path here the child has already been waited for,
// or no child was ever started, and the watch is nil — so a caller that sees an
// error and a nil watch removes the staged jail, and a caller that sees an error
// and a watch must not.
func (b *Booter) launch(spec ports.BootSpec) (*launchWatch, error) {
	argv := []string{
		"--id", spec.SandboxID,
		"--exec-file", b.cfg.ExecPath,
		"--uid", fmt.Sprint(b.cfg.RunUID),
		"--gid", fmt.Sprint(b.cfg.RunGID),
		"--chroot-base-dir", b.cfg.ChrootBase,
		"--netns", filepath.Join(b.cfg.NetNSDir, spec.Network.NetworkID()),
		"--resource-limit", b.cfg.ResourceLimit,
		"--",
		"--config-file", "/fc.json",
		"--no-api",
	}
	cmd := exec.Command(b.cfg.JailerPath, argv...)
	cmd.Env = append(os.Environ(), b.cfg.JailerEnv...)
	// A fresh session, because the VMM must not die with the process that
	// launched it (run.sh:568 runs under setsid).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// stdin closed: with --no-api nothing reads the console from a terminal,
	// and an inherited stdin is a descriptor the VMM would hold forever.
	cmd.Stdin = nil
	// serial.log is created (and truncated) before the VMM starts, the way
	// run.sh:391 touches it: the VMM opens serial_out_path to write the guest
	// console, and a missing file would be a boot failure unrelated to anything
	// the caller did.
	//
	// It is truncated HERE rather than in stage() because this is the moment
	// the run begins: a stale console from a previous attempt at the same
	// sandbox id would otherwise be quoted as if the current VMM had written it.
	serialPath := b.cfg.SerialLogPath(spec.SandboxID)
	if err := truncateForRun(serialPath); err != nil {
		return nil, fmt.Errorf("firecracker: create console log %s: %w", serialPath, err)
	}

	// The jailer's own stderr is where Firecracker's startup failure lands,
	// since the jailer redirects nothing (run.sh:627-628). It goes to the
	// sandbox directory -- OUTSIDE root/, so it survives independently of the
	// chroot -- and is one of the two paths Boot reports as a console candidate
	// (ConsoleLogPaths), which is how a failed boot can be quoted back.
	stderrPath := b.cfg.StderrLogPath(spec.SandboxID)
	f, err := os.OpenFile(stderrPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("firecracker: open jailer stderr log %s: %w", stderrPath, err)
	}
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		f.Close()
		return nil, fmt.Errorf("firecracker: start jailer %s: %w", b.cfg.JailerPath, err)
	}
	// The parent closes its copy so the child is the only holder; the child
	// keeps writing to the same file.
	if err := f.Close(); err != nil {
		// The child IS running and nothing owns it yet, so it must not be
		// abandoned: a child nobody waits on is a zombie holding its pid, and a
		// jailer that never wrote its pid file would leave a VMM nobody can
		// name.
		closeErr := fmt.Errorf("firecracker: close jailer stderr after start: %w", err)
		if serr := b.reapStarted(spec.SandboxID, cmd); serr != nil {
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
	w := &launchWatch{cmd: cmd, signal: make(chan struct{})}
	b.mu.Lock()
	b.pending[spec.SandboxID] = w
	b.mu.Unlock()
	go b.reap(w)
	return w, nil
}

// reapStarted stops and reaps a jailer that was started but cannot be handed to
// the caller, and reports what could not be done.
//
// It covers the window between cmd.Start and the watcher being installed: an
// error returned there would otherwise leave a process with no pid file, no
// watch and no owner.
func (b *Booter) reapStarted(sandboxID string, cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	var errs []error
	if err := kill(pid); err != nil {
		errs = append(errs, err)
	}
	if err := awaitGone(cleanupContext(context.Background()), pid); err != nil {
		errs = append(errs, fmt.Errorf("%w: jailer pid %d for sandbox %q", err, pid, sandboxID))
	}
	// Wait is what reaps it, and it must run even if the kill failed: the
	// process is this one's child either way.
	_ = cmd.Wait()
	return errors.Join(errs...)
}

// awaitFailed is Boot's cleanup for a launch that never produced a pid file.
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
func (b *Booter) awaitFailed(ctx context.Context, sandboxID string, w *launchWatch, cause error) error {
	dir := b.cfg.SandboxDir(sandboxID)

	var survivors []error
	// An orphaned VMM is stopped first: its pid is the only handle that exists
	// once the jailer is gone.
	if ref, ok := b.readPidFile(sandboxID); ok {
		pid := int(ref)
		if pid == w.pid() {
			// The jailer turned itself into the VMM (or wrote its own pid): the
			// reaper already owns this child's Wait, so it is killed and the
			// reaper's result awaited rather than waited on twice.
			if err := kill(w.pid()); err != nil {
				survivors = append(survivors, err)
			}
			if err := waitForExit(cleanupContext(ctx), w); err != nil {
				survivors = append(survivors, fmt.Errorf("pid %d: %w", pid, err))
			}
		} else if err := kill(pid); err != nil {
			survivors = append(survivors, err)
		} else if err := awaitGone(cleanupContext(ctx), pid); err != nil {
			survivors = append(survivors, fmt.Errorf("pid %d: %w", pid, err))
		}
	}
	// Then the jailer, if it is still running.
	if exited, _ := w.status(); !exited && w.pid() != 0 {
		if err := kill(w.pid()); err != nil {
			survivors = append(survivors, err)
		}
		if err := waitForExit(cleanupContext(ctx), w); err != nil {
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
	if err := removeJailTree(dir); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

// waitForExit waits for the reaper to record w's exit, without calling Wait
// itself: the reaper goroutine is the sole owner of that call, and a second one
// on the same *exec.Cmd is a data race (and a documented misuse).
//
// It returns ctx.Err() if the record does not arrive before the (detached,
// bounded) cleanup context expires, so a process that ignores SIGKILL is reported
// as a survivor rather than blocking forever.
func waitForExit(ctx context.Context, w *launchWatch) error {
	if exited, _ := w.status(); exited {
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
func (b *Booter) readPidFile(sandboxID string) (model.MachineRef, bool) {
	data, err := os.ReadFile(b.cfg.PidFilePath(sandboxID))
	if err != nil {
		return 0, false
	}
	ref, err := config.ParsePid(data)
	if err != nil {
		return 0, false
	}
	return ref, true
}
