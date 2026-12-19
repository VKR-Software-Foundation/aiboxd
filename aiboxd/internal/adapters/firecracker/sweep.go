package firecracker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// SweepOrphans removes jail directories left behind by a daemon that died, and
// kills the VMMs it can PROVE are still running in them.
//
// WHY THIS EXISTS: Boot spawns the jailer with Setsid (boot.go:397), so a VMM
// outlives the daemon that started it. There is no Pdeathsig to rely on —
// PR_SET_PDEATHSIG is cleared across execve and the jailer execs into the VMM, so
// it cannot reach the orphan — and Repo is in memory, so a
// restarted daemon has no record of what is still running. A startup sweep is the
// only place the host's own state can be reconciled.
//
// IT IS A STARTUP OPERATION, which is what makes it safe: the caller holds the
// exclusive lock on <ChrootBase>/.aiboxd.lock, so no other daemon is booting a
// jail into this base while the sweep scans it. Without that lock the scan has a
// real race — a jail created a moment ago has no pid file yet and would be
// removed as litter.
//
// THREE VERDICTS, one per directory (sweep_plan.go):
//
//   - litter (no pid, dead pid, zombie pid) -> removed, no signal;
//   - proven orphan (live pid, ownership proof passed) -> SIGKILL, await it
//     gone, then removed;
//   - unproven (live pid, proof failed) -> directory KEPT and one line logged.
//
// The last case is the operator decision: the sweep never deletes an unproven
// jail and never signals a pid it cannot prove. Keeping the directory is also
// the evidence for diagnosing why the proof failed.
//
// It returns how many directories it removed, how many pids it killed and how
// many it kept. An error is returned only for a failure that stopped the scan
// (an unreadable jail level); a single directory that could not be removed is
// logged and counted as not swept, so one damaged jail cannot abort the rest of
// the sweep.
func (r *Runtime) SweepOrphans(ctx context.Context, log func(string, ...any)) (swept, killed, kept int, err error) {
	if log == nil {
		log = func(string, ...any) {}
	}

	// The jailer nests jails one level under ChrootBase:
	// <ChrootBase>/<exec-base>/<id>/root (run.sh:45-51). Only that ONE level is
	// scanned: walking deeper would find root/ and treat a jail's own contents
	// as a jail.
	level := filepath.Join(r.cfg.ChrootBase, r.execBase())
	entries, err := os.ReadDir(level)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Nothing has ever been booted here, or the base was just created.
			// That is "swept nothing", not a startup problem.
			return 0, 0, 0, nil
		}
		return 0, 0, 0, fmt.Errorf("firecracker: sweep: read jail level %s: %w", level, err)
	}

	probes := procProbes{execBase: r.execBase()}
	for _, de := range entries {
		if !de.IsDir() {
			// A stray file at the jail level is not a jail. Leave it alone: the
			// sweep removes jails, not anything it happens to find.
			continue
		}
		id := de.Name()
		entry := jailEntry{
			Dir:      filepath.Join(level, id),
			JailRoot: r.jailRoot(id),
			PidFile:  r.pidFilePath(id),
		}

		d := decideSweep(entry, probes)
		switch d.verdict {
		case sweepRemove:
			if rerr := removeJailTree(entry.Dir); rerr != nil {
				log("sweep: %s: %v", entry.Dir, rerr)
				continue
			}
			log("sweep: removed stale jail %s", entry.Dir)
			swept++

		case sweepKillThenRemove:
			// d.kills is 1 by construction here; decideSweep only reaches this
			// verdict after ProveOwns returned nil for this pid and this root.
			if kerr := killSingle(d.pid); kerr != nil {
				log("sweep: %s: pid %d: %v (jail kept)", entry.Dir, d.pid, kerr)
				kept++
				continue
			}
			if gerr := r.awaitGone(ctx, d.pid); gerr != nil {
				// Same rule as Stop (stop.go:77-80): the process outlived the
				// signal, so keep the tree — it is the evidence, and unlinking
				// it from under a live VMM would be worse than leaving it.
				log("sweep: %s: pid %d: %v (jail kept for diagnosis)", entry.Dir, d.pid, gerr)
				kept++
				continue
			}
			killed++
			if rerr := removeJailTree(entry.Dir); rerr != nil {
				log("sweep: killed pid %d but %v", d.pid, rerr)
				continue
			}
			log("sweep: killed orphan pid %d and removed %s", d.pid, entry.Dir)
			swept++

		case sweepKeepAndLog:
			log("sweep: cannot prove ownership of %s (pid %d): %v; jail kept", entry.Dir, d.pid, d.reason)
			kept++
		}
	}
	return swept, killed, kept, nil
}

// killSingle SIGKILLs one pid and maps "already gone" to success, exactly as
// Stop's kill does. It is a SINGLE pid, never a process group: the ref is the
// jailer's pid file, and signalling -pid would take out whatever else shares the
// group.
//
// It is a package function rather than Runtime.kill so the sweep's kill count
// cannot accidentally become a group kill by reusing a helper that later grows
// that meaning.
func killSingle(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("%w: %d", ErrInvalidRef, pid)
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

// procProbes is sweepProbes over the real /proc and the real pid file.
//
// It carries the adapter's exec basename because the proof needs it (probe 2)
// and because a probe interface that reached for package state would make two
// runtimes in one process interfere. It is built per sweep from r.execBase(), so
// there is one source of truth for the name.
type procProbes struct {
	execBase string
}

// ReadPidFile returns the pid the jailer wrote. A missing file is
// errPidFileAbsent; a file that exists but is not a pid keeps ErrPidFileMissing
// from parsePid, so the two litter classes stay distinguishable.
func (procProbes) ReadPidFile(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, errPidFileAbsent
		}
		return 0, fmt.Errorf("read pid file %s: %w", path, err)
	}
	ref, err := parsePid(b)
	if err != nil {
		return 0, err
	}
	return int(ref), nil
}

// Alive reports whether pid is signalable. EPERM means it exists under another
// uid, which is not gone.
func (procProbes) Alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Zombie reports whether pid has exited and awaits reaping. It reuses the
// adapter's own reader: a zombie is a liveness fact, never an identity, which is
// the property isZombie was written to preserve.
func (procProbes) Zombie(pid int) bool { return isZombie(pid) }

// ProveOwns is the ownership proof, with the exec basename this probe was built
// with.
func (p procProbes) ProveOwns(pid int, jailRoot string) error {
	return proveOwnsJail(pid, jailRoot, p.execBase)
}

var _ sweepProbes = procProbes{}
