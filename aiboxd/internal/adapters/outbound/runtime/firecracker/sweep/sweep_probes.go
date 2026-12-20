package sweep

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

// procProbes is sweepProbes over the real /proc and the real pid file.
//
// It carries the adapter's exec basename because the proof needs it (probe 2)
// and because a probe interface that reached for package state would make two
// runtimes in one process interfere. It is built per sweep from the config, so
// there is one source of truth for the name.
type procProbes struct {
	execBase string
}

// ReadPidFile returns the pid the jailer wrote. A missing file is
// errPidFileAbsent; a file that exists but is not a pid keeps
// config.ErrPidFileMissing from config.ParsePid, so the two litter classes stay
// distinguishable.
func (procProbes) ReadPidFile(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, errPidFileAbsent
		}
		return 0, fmt.Errorf("read pid file %s: %w", path, err)
	}
	ref, err := config.ParsePid(data)
	if err != nil {
		return 0, err
	}
	return int(ref), nil
}

// Alive reports whether pid is signalable. EPERM means it exists under another
// uid, which is not gone.
func (procProbes) Alive(pid int) bool { return processExists(pid) }

// Zombie reports whether pid has exited and awaits reaping. A zombie is a
// liveness fact, never an identity.
func (procProbes) Zombie(pid int) bool { return isZombie(pid) }

// ProveOwns is the ownership proof, with the exec basename this probe was built
// with.
func (p procProbes) ProveOwns(pid int, jailRoot string) error {
	return proveOwnsJail(pid, jailRoot, p.execBase)
}

var _ sweepProbes = procProbes{}

// killSingle SIGKILLs one pid and maps "already gone" to success, exactly as
// Stop's kill does. It is a SINGLE pid, never a process group: the ref is the
// jailer's pid file, and signalling -pid would take out whatever else shares the
// group.
//
// It is a package function rather than a Sweeper method so the sweep's kill
// count cannot accidentally become a group kill by reusing a helper that later
// grows that meaning.
func killSingle(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("%w: %d", config.ErrInvalidRef, pid)
	}
	err := syscall.Kill(pid, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
		// It died between the decision and the signal: nothing to do.
		return nil
	}
	return fmt.Errorf("firecracker: sweep: kill pid %d: %w", pid, err)
}

// awaitGone waits for pid to stop running after the signal.
//
// Two conditions end the wait, and both mean "dead for the sweep's purposes":
// ESRCH (the pid no longer exists) and a zombie (it exited and only reaping is
// outstanding, which belongs to whoever spawned it). A zombie is LIVENESS, never
// identity: no argv or command name is read, so this is not the process-table
// match constraint 1 forbids.
func awaitGone(ctx context.Context, pid int) error {
	deadline := time.Now().Add(killGracePeriod)
	tick := time.NewTicker(killPollEvery)
	defer tick.Stop()
	for {
		if !processExists(pid) || isZombie(pid) {
			return nil
		}
		if time.Now().After(deadline) {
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

// killGracePeriod bounds how long the sweep waits for the signal to take effect
// before deciding the pid survived. SIGKILL has no handler, so this is waiting
// for the kernel to reap, not for the process to cooperate.
var killGracePeriod = 2 * time.Second

// killPollEvery is how often the sweep re-checks liveness during the grace
// period.
var killPollEvery = 5 * time.Millisecond

// processExists reports whether pid is signalable. EPERM means it exists under
// another uid, which is not gone.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// isZombie reports whether pid has exited and awaits reaping, read from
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
// already gone is success, so a repeated sweep stays harmless.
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
