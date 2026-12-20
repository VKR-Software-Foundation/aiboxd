package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// THE DEFECT THESE TESTS GUARD: sandbox ids restart at sb-1 on every daemon
// process, and the netns name is a pure function of the id, while /var/run/netns
// is OUTSIDE -chroot-base and therefore survives the restart. The first create
// after a restart then collides with the previous daemon's handle, and the
// failure path is the dangerous one: a blind `ip netns del` would remove a LIVE
// namespace.
//
// The reconcile is the startup half of the fix: it removes only handles that no
// process holds. It runs under the SAME chroot-base lock as the jail sweep, and
// is skipped for -backend=fake for the same reason the sweep is: the fake has no
// namespaces and no host, so `make conformance` must not scan anything.

// netnsReconcilerStub is a scripted NetNSReconciler that records how often it was
// asked to reconcile.
type netnsReconcilerStub struct {
	calls   int
	removed int
	kept    int
	err     error
}

func (s *netnsReconcilerStub) ReconcileNetNS(ctx context.Context, log func(string, ...any)) (int, int, error) {
	s.calls++
	if log != nil {
		log("stub reconcile reached")
	}
	return s.removed, s.kept, s.err
}

var _ backend.NetNSReconciler = (*netnsReconcilerStub)(nil)

// TestStartupReconcilesNetNSSOnlyOnTheRealBackend pins the backend gate and the
// ordering: after the jail sweep, under the same lock, real only.
//
// Mutation that reddens it: dropping the backend check on the reconcile (the
// fake branch then calls it: calls=1 and, since the reconcile is real, a scan of
// /var/run/netns inside `make conformance`), or calling it BEFORE the lock is
// taken (asserted through the jail sweep's log order below).
func TestStartupReconcilesNetNSOnlyOnTheRealBackend(t *testing.T) {
	t.Run("real reconciles after the sweep", func(t *testing.T) {
		base := t.TempDir()
		sweeper := &orphanSweeperStub{}
		netns := &netnsReconcilerStub{removed: 1, kept: 1}

		var logs []string
		lock, err := backend.StartupSweepLogged(context.Background(), options.BackendReal, base, sweeper, func(f string, a ...any) {
			logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
		}, netns)
		if err != nil {
			t.Fatalf("StartupSweepLogged(real): %v", err)
		}
		if lock != nil {
			defer lock.Close()
		} else {
			t.Fatal("StartupSweepLogged(real) returned no lock file")
		}
		if netns.calls != 1 {
			t.Fatalf("the netns reconcile ran %d time(s) on the real backend, want 1", netns.calls)
		}

		// The order is the contract: the jail sweep first, the netns reconcile
		// second. Both run under the lock the caller now holds.
		order := make([]int, 2)
		for i, l := range logs {
			switch {
			case strings.Contains(l, "stub sweep reached"):
				order[0] = i + 1
			case strings.Contains(l, "stub reconcile reached"):
				order[1] = i + 1
			}
		}
		if order[0] == 0 || order[1] == 0 || order[0] > order[1] {
			t.Fatalf("log order = sweep@%d reconcile@%d, want the jail sweep first:\n  %s",
				order[0], order[1], strings.Join(logs, "\n  "))
		}
	})

	t.Run("fake does not reconcile", func(t *testing.T) {
		base := t.TempDir()
		sweeper := &orphanSweeperStub{}
		netns := &netnsReconcilerStub{}

		lock, err := backend.StartupSweepLogged(context.Background(), options.BackendFake, base, sweeper, func(string, ...any) {}, netns)
		if err != nil {
			t.Fatalf("StartupSweepLogged(fake): %v", err)
		}
		if lock != nil {
			lock.Close()
		}
		if netns.calls != 0 {
			t.Fatalf("the netns reconcile ran %d time(s) on -backend=fake, want 0: the fake "+
				"backend has no namespaces and `make conformance` must not scan the host's",
				netns.calls)
		}
	})
}

// TestStartupLogsTheNetNSSummary is the observability half: one line, in the same
// style as the jail summary, reporting what the reconcile removed and kept.
//
// Mutation that reddens it: not logging the counts (or logging nothing), which
// makes a deleted-or-kept namespace invisible in the startup log.
func TestStartupLogsTheNetNSSummary(t *testing.T) {
	base := t.TempDir()
	netns := &netnsReconcilerStub{removed: 3, kept: 2}

	var logs []string
	lock, err := backend.StartupSweepLogged(context.Background(), options.BackendReal, base, &orphanSweeperStub{}, func(f string, a ...any) {
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	}, netns)
	if err != nil {
		t.Fatalf("StartupSweepLogged: %v", err)
	}
	if lock != nil {
		defer lock.Close()
	}

	var summaries []string
	for _, l := range logs {
		if strings.Contains(l, "netns") && strings.Contains(l, "removed") && strings.Contains(l, "kept") {
			summaries = append(summaries, l)
		}
	}
	if len(summaries) != 1 {
		t.Fatalf("netns summary lines = %d (%v), want exactly 1", len(summaries), logs)
	}
	for _, want := range []string{"3 netns handle(s) removed", "2 kept"} {
		if !strings.Contains(summaries[0], want) {
			t.Fatalf("summary %q does not contain %q", summaries[0], want)
		}
	}
}

// TestStartupContinuesWhenTheNetNSReconcileFails: the same rule as the jail
// sweep. A reconcile that could not finish leaves handles behind, which is
// recoverable; refusing to serve is not.
//
// Mutation that reddens it: returning the reconcile error, which would make
// startup fail on exactly the host state the reconcile exists to repair.
func TestStartupContinuesWhenTheNetNSReconcileFails(t *testing.T) {
	base := t.TempDir()
	boom := errors.New("network: list /var/run/netns: permission denied")
	netns := &netnsReconcilerStub{err: boom}

	var logs []string
	lock, err := backend.StartupSweepLogged(context.Background(), options.BackendReal, base, &orphanSweeperStub{}, func(f string, a ...any) {
		logs = append(logs, strings.TrimSpace(fmt.Sprintf(f, a...)))
	}, netns)
	if lock != nil {
		defer lock.Close()
	}
	if err != nil {
		t.Fatalf("StartupSweepLogged returned %v on a reconcile error, want nil: a reconcile "+
			"problem must not stop the control plane", err)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "netns reconcile failed") || !strings.Contains(joined, "permission denied") {
		t.Fatalf("logs = %v, want a line saying the reconcile failed and carrying the error", logs)
	}
}
