// Package sweep is the startup orphan sweep: the reconciliation of the host's
// jail directories against the pids that claim them, run by a daemon that has no
// memory of what the previous one started.
//
// It is split the way the question is: sweep.go walks the jail level and acts,
// sweep_plan.go is the pure verdict table, sweep_probes.go are the host probes
// the table consults, and ownership.go is the proof that a live pid really is a
// VMM this adapter booted into that jail.
package sweep

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Sweeper removes jail directories left behind by a daemon that died, and kills
// the VMMs it can PROVE are still running in them.
type Sweeper struct {
	cfg config.Config
}

// New returns a Sweeper over cfg. It touches neither the filesystem nor /proc:
// the sweep runs as one explicit call.
func New(cfg config.Config) *Sweeper { return &Sweeper{cfg: cfg} }

// SweepOrphans removes jail directories left behind by a daemon that died, and
// kills the VMMs it can PROVE are still running in them.
//
// WHY THIS EXISTS: Boot spawns the jailer with Setsid (boot's launch), so a VMM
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
//
// The verdict table is in sweep_plan.go and the host probes it consults are in
// sweep_probes.go.
func (s *Sweeper) SweepOrphans(ctx context.Context, log func(string, ...any)) (swept, killed, kept int, err error) {
	if log == nil {
		log = func(string, ...any) {}
	}

	// The jailer nests jails one level under ChrootBase:
	// <ChrootBase>/<exec-base>/<id>/root (run.sh's `JAIL_PARENT`/`JAIL_ROOT` layout). Only that ONE level is
	// scanned: walking deeper would find root/ and treat a jail's own contents
	// as a jail.
	level := filepath.Join(s.cfg.ChrootBase, s.cfg.ExecBase())
	entries, err := os.ReadDir(level)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Nothing has ever been booted here, or the base was just created.
			// That is "swept nothing", not a startup problem.
			return 0, 0, 0, nil
		}
		return 0, 0, 0, fmt.Errorf("firecracker: sweep: read jail level %s: %w", level, err)
	}

	probes := procProbes{execBase: s.cfg.ExecBase()}
	for _, de := range entries {
		if !de.IsDir() {
			// A stray file at the jail level is not a jail. Leave it alone: the
			// sweep removes jails, not anything it happens to find.
			continue
		}
		id := de.Name()
		entry := JailEntry{
			Dir:      filepath.Join(level, id),
			JailRoot: s.cfg.JailRoot(id),
			PidFile:  s.cfg.PidFilePath(id),
		}

		d := DecideSweep(entry, probes)
		switch d.Verdict {
		case SweepRemove:
			// NO COPY-BACK, DELIBERATELY. Stop copies the jail's writable drive
			// back before it removes the tree (process.copyJailWritable), because
			// it confirmed the VMM is gone and that disk is the guest's writes;
			// the sweep does not, and must not, do the same here. A jail it finds
			// is one a daemon left behind when it died: the VMM was never stopped,
			// so the jail copy was never fsync'd and the drive never closed in
			// order, and nothing verified it. Publishing those bytes onto the host
			// artifact would present an unverified disk as a durable one — worse
			// than leaving the pre-boot artifact in place. Only a clean stop, which
			// passed AwaitGone, is allowed to publish.
			if rerr := proc.RemoveJailTree(entry.Dir); rerr != nil {
				log("sweep: %s: %v", entry.Dir, rerr)
				continue
			}
			if cgErr := proc.RemoveCgroup(s.cfg, id); cgErr != nil {
				log("sweep: %s: cgroup cleanup: %v", entry.Dir, cgErr)
			}
			log("sweep: removed stale jail %s", entry.Dir)
			swept++

		case SweepKillThenRemove:
			// d.Kills is 1 by construction here; DecideSweep only reaches this
			// verdict after ProveOwns returned nil for this pid and this root.
			if kerr := killSingle(d.Pid); kerr != nil {
				log("sweep: %s: pid %d: %v (jail kept)", entry.Dir, d.Pid, kerr)
				kept++
				continue
			}
			if gerr := proc.AwaitGone(ctx, d.Pid); gerr != nil {
				// Same rule as Stop: the process outlived the signal, so keep
				// the tree — it is the evidence, and unlinking it from under a
				// live VMM would be worse than leaving it.
				log("sweep: %s: pid %d: %v (jail kept for diagnosis)", entry.Dir, d.Pid, gerr)
				kept++
				continue
			}
			killed++
			// Still no copy-back: the VMM is dead now, but it died by SIGKILL
			// from a daemon that had no record of the sandbox, not by the clean
			// stop that seals the drive. See the SweepRemove case above.
			if rerr := proc.RemoveJailTree(entry.Dir); rerr != nil {
				log("sweep: killed pid %d but %v", d.Pid, rerr)
				continue
			}
			if cgErr := proc.RemoveCgroup(s.cfg, id); cgErr != nil {
				log("sweep: %s: cgroup cleanup: %v", entry.Dir, cgErr)
			}
			log("sweep: killed orphan pid %d and removed %s", d.Pid, entry.Dir)
			swept++

		case SweepKeepAndLog:
			log("sweep: cannot prove ownership of %s (pid %d): %v; jail kept", entry.Dir, d.Pid, d.Reason)
			kept++
		}
	}
	return swept, killed, kept, nil
}
