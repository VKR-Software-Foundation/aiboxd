package backend

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// THE CONTRACTS THESE TESTS GUARD, and the operator decisions behind them:
//
//  1. A SECOND DAEMON MUST NOT START. The lock on <ChrootBase>/.aiboxd.lock is
//     exclusive and held for the process lifetime, and failing to take it FAILS
//     STARTUP with an error naming the path. Two daemons would both sweep the
//     same chroot base, and each would prove-or-kill jails the other is using.
//
//  2. A SWEEP ERROR MUST NOT STOP THE CONTROL PLANE. The sweep runs after the
//     lock and before net.Listen; a failure is logged and startup continues.
//     That is deliberately the opposite of (1): a held lock means somebody else
//     owns the base, a failed sweep means we could not tidy it.

// orphanSweeperStub is a scripted OrphanSweeper that records how often it was
// asked to sweep.
type orphanSweeperStub struct {
	calls int
	err   error
}

func (s *orphanSweeperStub) SweepOrphans(ctx context.Context, log func(string, ...any)) (int, int, int, error) {
	s.calls++
	if log != nil {
		log("stub sweep reached")
	}
	return 2, 1, 0, s.err
}

var _ OrphanSweeper = (*orphanSweeperStub)(nil)

// TestStartupRefusesWhenTheLockIsHeld takes the lock the way a running daemon
// would, then asserts startup refuses and names the path.
//
// Mutation that reddens it: dropping LOCK_NB. The attempt then BLOCKS, so the
// call is made in a goroutine with a bounded wait — a blocking mutation is
// reported as a failure ("did not refuse; it waited") instead of hanging the
// suite. Changing LOCK_EX to LOCK_SH reddens it too: two lock holders would be
// admitted.
func TestStartupRefusesWhenTheLockIsHeld(t *testing.T) {
	base := t.TempDir()
	lockPath := filepath.Join(base, options.LockFileName)

	// The daemon that is already running.
	held, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("pre-take the lock: %v", err)
	}

	sweeper := &orphanSweeperStub{}
	type result struct {
		lock *os.File
		err  error
	}
	done := make(chan result, 1)
	go func() {
		lock, err := StartupSweepLogged(context.Background(), options.BackendReal, base, sweeper, func(string, ...any) {}, nil)
		done <- result{lock: lock, err: err}
	}()

	var res result
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("startup did not refuse within 5s while another daemon holds %s: a second "+
			"daemon that BLOCKS on the lock has not refused, and under a service manager it "+
			"looks like a slow start with no error at all", lockPath)
	}
	if res.lock != nil {
		res.lock.Close()
	}
	if res.err == nil {
		t.Fatalf("startup started while another daemon holds %s", lockPath)
	}
	if !errors.Is(res.err, errLockHeld) {
		t.Fatalf("error %v does not wrap errLockHeld", res.err)
	}
	if !strings.Contains(res.err.Error(), lockPath) {
		t.Fatalf("error %q does not name the lock path %q: the operator cannot tell WHAT "+
			"was already held", res.err.Error(), lockPath)
	}
	if sweeper.calls != 0 {
		t.Fatalf("the sweep ran %d time(s) after the lock was refused: nothing may touch the "+
			"chroot base it could not own", sweeper.calls)
	}
}

// TestStartupSweepsOnlyOnTheRealBackend pins the backend gate.
//
// Mutation that reddens it: dropping the backend check. Under -backend=fake the
// stub is called and a lock file is created in a directory the fake backend was
// never given, which would make `make conformance` (no -backend) touch a chroot
// base that does not exist for it.
func TestStartupSweepsOnlyOnTheRealBackend(t *testing.T) {
	t.Run("real sweeps", func(t *testing.T) {
		base := t.TempDir()
		sweeper := &orphanSweeperStub{}
		lock, err := StartupSweepLogged(context.Background(), options.BackendReal, base, sweeper, func(string, ...any) {}, nil)
		if err != nil {
			t.Fatalf("StartupSweepLogged(real): %v", err)
		}
		if lock == nil {
			t.Fatal("StartupSweepLogged(real) returned no lock file: the chroot base is unowned")
		}
		lock.Close()
		if sweeper.calls != 1 {
			t.Fatalf("the real backend swept %d time(s), want 1", sweeper.calls)
		}
	})

	t.Run("fake does not", func(t *testing.T) {
		base := t.TempDir()
		sweeper := &orphanSweeperStub{}
		lock, err := StartupSweepLogged(context.Background(), options.BackendFake, base, sweeper, func(string, ...any) {}, nil)
		if err != nil {
			t.Fatalf("StartupSweepLogged(fake): %v", err)
		}
		if lock != nil {
			lock.Close()
			t.Fatal("the fake backend took a chroot base lock: it has no chroot base")
		}
		if sweeper.calls != 0 {
			t.Fatalf("the fake backend swept %d time(s), want 0: `make conformance` runs "+
				"against it", sweeper.calls)
		}
		if _, err := os.Stat(filepath.Join(base, options.LockFileName)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the fake backend created a lock file (stat err %v); -backend=fake must "+
				"not touch a chroot base", err)
		}
	})
}

// TestStartupContinuesWhenTheSweepFails is the other half of the lock decision:
// a sweep failure is logged, not fatal, so a damaged jail cannot stop the control
// plane from serving.
//
// Mutation that reddens it: returning the sweep error. Startup then fails on
// exactly the host state the sweep exists to repair.
func TestStartupContinuesWhenTheSweepFails(t *testing.T) {
	base := t.TempDir()
	boom := errors.New("firecracker: remove jail tree /x: permission denied")
	sweeper := &orphanSweeperStub{err: boom}

	var logs []string
	lock, err := StartupSweepLogged(context.Background(), options.BackendReal, base, sweeper, func(f string, a ...any) {
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	}, nil)
	if lock != nil {
		defer lock.Close()
	}
	if err != nil {
		t.Fatalf("StartupSweepLogged returned %v on a sweep error, want nil: a sweep problem "+
			"must not stop the control plane", err)
	}
	if sweeper.calls != 1 {
		t.Fatalf("swept %d time(s), want 1", sweeper.calls)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "startup sweep failed") || !strings.Contains(joined, "permission denied") {
		t.Fatalf("logs = %v, want a line saying the sweep failed and carrying the error", logs)
	}
}

// TestStartupLogsOneSummaryLine pins the summary: exactly one line reporting the
// three counts, so an operator can see what the sweep did.
//
// Mutation that reddens it: not logging the counts (logging only "swept" or
// nothing), which leaves an orphan kill invisible in the startup log.
func TestStartupLogsOneSummaryLine(t *testing.T) {
	base := t.TempDir()
	var logs []string
	lock, err := StartupSweepLogged(context.Background(), options.BackendReal, base, &orphanSweeperStub{},
		func(f string, a ...any) {
			logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
		}, nil)
	if err != nil {
		t.Fatalf("StartupSweepLogged: %v", err)
	}
	if lock != nil {
		defer lock.Close()
	}

	var summaries []string
	for _, l := range logs {
		if strings.Contains(l, "startup sweep:") && strings.Contains(l, "removed") {
			summaries = append(summaries, l)
		}
	}
	if len(summaries) != 1 {
		t.Fatalf("summary lines = %d (%v), want exactly 1", len(summaries), logs)
	}
	for _, want := range []string{"2 jail(s) removed", "1 orphan(s) killed", "0 kept"} {
		if !strings.Contains(summaries[0], want) {
			t.Fatalf("summary %q does not contain %q", summaries[0], want)
		}
	}
}

// TestStartupLockIsReleasedByClose documents the lifetime rule: the lock lives as
// long as the returned file is open. This is what makes "held for the process
// lifetime" true without any explicit unlock call.
//
// Mutation that reddens it: closing the fd inside StartupSweepLogged (the second
// attempt below would then succeed) — i.e. holding the fd but not letting the
// caller keep it.
func TestStartupLockIsReleasedByClose(t *testing.T) {
	base := t.TempDir()
	first, err := StartupSweepLogged(context.Background(), options.BackendReal, base, &orphanSweeperStub{}, func(string, ...any) {}, nil)
	if err != nil {
		t.Fatalf("first StartupSweepLogged: %v", err)
	}
	if first == nil {
		t.Fatal("no lock file returned")
	}

	// While it is open, a second attempt must be refused.
	if _, err := StartupSweepLogged(context.Background(), options.BackendReal, base, &orphanSweeperStub{}, func(string, ...any) {}, nil); !errors.Is(err, errLockHeld) {
		first.Close()
		t.Fatalf("second startup while the first lock is open: %v, want errLockHeld", err)
	}

	// Closed: the lock is released, so a later start may proceed.
	if err := first.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	second, err := StartupSweepLogged(context.Background(), options.BackendReal, base, &orphanSweeperStub{}, func(string, ...any) {}, nil)
	if err != nil {
		t.Fatalf("startup after close: %v (the lock was not released)", err)
	}
	if second != nil {
		second.Close()
	}
}
