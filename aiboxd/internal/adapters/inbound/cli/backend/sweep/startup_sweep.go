package sweep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// lockFileName is the file whose exclusive flock means "this daemon owns this
// chroot base". It lives INSIDE the base because that is the resource it
// protects: two daemons pointed at one <ChrootBase> would each see the other's
// jails as litter, and each sweep would be racing the other's boots.
const lockFileName = ".aiboxd.lock"

// ErrLockHeld reports that another aiboxd already owns the chroot base.
//
// It is a STARTUP FAILURE, by operator decision: a second daemon that started
// anyway would sweep the first one's live jails. That is deliberately the
// opposite of the sweep's own failure rule (see startupSweepLogged): a sweep that
// could not finish leaves the base untidied, which is recoverable, while two
// owners corrupt each other.
var ErrLockHeld = errors.New("another aiboxd holds the chroot base lock")

// orphanSweeper is the narrow local view of firecracker.Runtime the startup
// gate needs.
//
// It is NOT a method on sandbox.Runtime on purpose. The in-memory fake has no
// chroot base, so adding SweepOrphans to the port would force every runtime to
// implement a concept one of them cannot have — and -backend=fake, which is what
// `make conformance` runs, would then have a method it must no-op. A type
// assertion at the composition root keeps that impossibility out of the port.
type OrphanSweeper interface {
	SweepOrphans(context.Context, func(string, ...any)) (swept, killed, kept int, err error)
}

// netnsReconciler is the narrow local view of network.Network the startup gate
// needs, in the same shape as orphanSweeper and for the same reason.
//
// IT IS NOT A METHOD ON sandbox.Network. The in-memory fake has no namespaces, so
// putting it on the port would force -backend=fake to implement a concept it
// cannot have. A type assertion at the composition root keeps that impossibility
// out of the port, exactly as orphanSweeper does for jails.
type NetNSReconciler interface {
	ReconcileNetNS(context.Context, func(string, ...any)) (removed, kept int, err error)
}

// StartupSweepLogged takes the chroot-base lock and, on the real backend, sweeps
// orphaned jails and reconciles netns handles. It is called BEFORE net.Listen,
// mirroring the auth refusal (daemonrun/serve.go): a daemon that cannot own its
// jail base must not be reachable.
//
// It returns the lock's open file so the caller keeps the descriptor for the
// process lifetime. Closing it releases the flock, which is why the caller must
// not close it while serving.
//
// An error from an UNPROVEN lock is fatal. A sweep failure is not: it is logged
// and the returned error is nil, because a jail the sweep could not tidy must not
// stop the control plane from serving.
//
// The log sink is a parameter so a test can assert the sweep's summary and error
// lines without capturing stdout.
//
// The order is the contract:
//
//  1. under -backend=fake, do nothing at all — no lock file, no sweep, no netns
//     reconcile (the fake has no chroot base and no namespaces, and conformance
//     must keep its behaviour);
//  2. take LOCK_EX|LOCK_NB on <chrootBase>/.aiboxd.lock and KEEP the fd;
//  3. sweep the jails, if this runtime can;
//  4. reconcile the netns handles, if this adapter can;
//  5. log one summary line per step, or its error, and continue.
//
// Step 1 comes first deliberately: locking a path under fake would create a file
// in a directory the fake backend was never given.
//
// The netns reconcile runs AFTER the jail sweep, still under the lock, because
// both are the same decision — "this daemon now owns this host" — and because the
// jail sweep is what kills the orphan VMMs that would otherwise still HOLD a
// namespace. A reconcile that ran first would find every surviving VMM's netns
// held and keep it, and then the sweep would kill the VMM, leaving a handle whose
// only holder is gone until the NEXT restart. Ordered this way, the handle that
// remains held at reconcile time is held by something the sweep could not prove
// was ours, and keeping it is correct.
func StartupSweepLogged(ctx context.Context, backend, chrootBase string, sweeper OrphanSweeper, log func(string, ...any), netns NetNSReconciler) (*os.File, error) {
	if backend != options.BackendReal {
		return nil, nil
	}
	if log == nil {
		log = func(string, ...any) {}
	}

	lockPath := filepath.Join(chrootBase, lockFileName)
	lock, err := LockFile(lockPath)
	if err != nil {
		return nil, err
	}

	// From here on the lock is held for the process lifetime. A failure below
	// does NOT release it: the caller has already been told startup failed and
	// the process is exiting, which releases the fd anyway.
	if sweeper == nil {
		// A real runtime that cannot sweep is a wiring gap, not a reason to
		// refuse to serve: say so once and continue.
		log("startup sweep: skipped (%s does not implement it)", "this runtime")
	} else {
		swept, killed, kept, serr := sweeper.SweepOrphans(ctx, log)
		switch {
		case serr != nil:
			// Logged, not returned: a sweep problem must not stop the control
			// plane. The operator sees it here and the daemon still serves.
			log("startup sweep failed (continuing): %v", serr)
		default:
			log("startup sweep: %d jail(s) removed, %d orphan(s) killed, %d kept", swept, killed, kept)
		}
	}

	// The netns reconcile, under the SAME lock, after the jail sweep: see the
	// ordering rationale in the doc comment. Its failure rule is the sweep's —
	// logged and survived, because a handle left behind is recoverable while a
	// control plane that refuses to serve is not.
	if netns == nil {
		log("startup netns reconcile: skipped (%s does not implement it)", "the network adapter")
		return lock, nil
	}
	removed, kept, nerr := netns.ReconcileNetNS(ctx, log)
	if nerr != nil {
		log("startup netns reconcile failed (continuing): %v", nerr)
		return lock, nil
	}
	log("startup netns reconcile: %d netns handle(s) removed, %d kept", removed, kept)
	return lock, nil
}

// SweepRecorder is the narrow view of sandbox.ArtifactStore the artifact sweep
// needs.
//
// It is a local interface rather than a direct sandbox.ArtifactStore field for the
// same reason orphanSweeper is: the sweep is one method of a larger port, and the
// daemon should be able to state exactly that dependency. Both the real store and
// the in-memory fake satisfy it, so the sweep runs on both backends.
type SweepRecorder interface {
	SweepTransient(ctx context.Context, liveSandboxes, liveSnapshots []string) (int, error)
}

// startupArtifactSweep reclaims sandbox and snapshot directories in the artifact
// store that no live sandbox and no existing snapshot names.
//
// It is the ARTIFACT sibling of startupSweepLogged's jail sweep, and shares its
// failure rule: logged, never returned, because an untidied tree is recoverable
// while a control plane that refuses to serve is not. It is a SEPARATE function
// because it runs on BOTH backends — the in-memory fake has an ArtifactStore too,
// and `make conformance` must observe the same call the real daemon makes — while
// the jail sweep is real-only and bound to the chroot lock.
//
// liveSandboxes is what the daemon HOLDS and liveSnapshots is what it can still
// restore; everything else under the store's sandbox and snapshot trees is state
// no operation will address again. The image cache is never touched (the port
// contract, domain/sandbox/ports/artifact.go:116-118).
func StartupArtifactSweep(ctx context.Context, store SweepRecorder, liveSandboxes, liveSnapshots []string, log func(string, ...any)) error {
	if store == nil {
		if log != nil {
			log("startup artifact sweep: skipped (no artifact store is wired)")
		}
		return nil
	}
	removed, err := store.SweepTransient(ctx, liveSandboxes, liveSnapshots)
	if err != nil {
		// Logged, not returned: a sweep that could not finish leaves the tree
		// untidied, which the next start retries.
		if log != nil {
			log("startup artifact sweep failed (continuing): %v", err)
		}
		return nil
	}
	if log != nil {
		log("startup sweep: %d transient artifact dir(s) removed", removed)
	}
	return nil
}

// LockFile opens path and takes an exclusive, non-blocking flock on it.
//
// LOCK_NB is what makes a second daemon FAIL rather than wait: a daemon blocking
// forever on a held lock has not refused, and under a service manager that looks
// like a slow start with no error at all.
func LockFile(path string) (*os.File, error) {
	return LockFileInProc(path, defaultProcRoot)
}

// LockFileInProc is LockFile with the procfs root supplied by the caller.
func LockFileInProc(path, procRoot string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			if info, statErr := os.Stat(path); statErr == nil && info.Mode().IsRegular() {
				if pid, unit, user, ok := SystemdServiceProcess(procRoot); ok {
					return nil, &systemdLockHeldError{pid: pid, unit: unit, user: user, path: path, cause: err}
				}
			}
		}
		return nil, fmt.Errorf("open the chroot base lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			if pid, unit, user, ok := systemdLockHolder(path, procRoot); ok {
				return nil, &systemdLockHeldError{pid: pid, unit: unit, user: user, path: path}
			}
			return nil, fmt.Errorf("%w: %s", ErrLockHeld, path)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return f, nil
}
