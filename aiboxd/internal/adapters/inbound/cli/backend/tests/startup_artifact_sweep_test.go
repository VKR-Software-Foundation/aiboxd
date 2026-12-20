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

// The transient-artifact sweep at startup.
//
// The sweep reclaims sandbox and snapshot directories that no live sandbox and
// no existing snapshot names — a create that died between Writable and
// Provision, a sandbox whose stop and snapshot both failed. Leaving them leaks
// their disk for the life of the deployment.
//
// # It is NOT the jail sweep
//
// StartupSweepLogged's sweep (OrphanSweeper) kills VMMs and is real-backend only,
// under the chroot lock. This one is the ARTIFACT tree, and it runs on BOTH
// backends: the fake has an ArtifactStore too, and `make conformance` must see
// the same call the real daemon makes. A fake that skipped it would make the
// conformance run prove nothing about it.

// TestStartupArtifactSweepRunsOnBothBackends: the sweep is a property of the
// ARTIFACT LAYER, not of the real backend, so -backend=fake must run it too.
// The fake records the live sets and removes nothing, which is what lets the
// test assert what the daemon PASSED rather than a count the fake invented.
//
// MUTATION: gate the call on options.BackendReal (copy the jail sweep's `if backend !=
// options.BackendReal { return }`) → the fake row is red and conformance stops covering
// the reclaim.
func TestStartupArtifactSweepRunsOnBothBackends(t *testing.T) {
	for _, backendName := range []string{options.BackendFake, options.BackendReal} {
		t.Run(backendName, func(t *testing.T) {
			store := &recordingArtifactStore{}
			log := &logCapture{}

			if err := backend.StartupArtifactSweep(context.Background(), store, []string{"sb-live"}, []string{"sb-preserved"}, log.logf); err != nil {
				t.Fatalf("StartupArtifactSweep: %v", err)
			}
			if len(store.calls) != 1 {
				t.Fatalf("SweepTransient called %d time(s), want 1", len(store.calls))
			}
			got := store.calls[0]
			if strings.Join(got.sandboxes, ",") != "sb-live" {
				t.Errorf("live sandboxes = %v, want [sb-live]", got.sandboxes)
			}
			if strings.Join(got.snapshots, ",") != "sb-preserved" {
				t.Errorf("live snapshots = %v, want [sb-preserved]", got.snapshots)
			}
			if len(log.lines) != 1 || !strings.Contains(log.lines[0], "transient artifact dir(s) removed") {
				t.Errorf("log = %v, want one summary line naming the transient artifacts", log.lines)
			}
		})
	}
}

// TestStartupArtifactSweepFailureIsNotFatal: a sweep that fails leaves the tree
// untidied, which is recoverable; a control plane that refuses to serve is not.
// The error is logged and the daemon continues — the SAME rule the jail sweep
// follows.
//
// MUTATION: return the error → red, and one unwritable directory stops the
// daemon from serving at all.
func TestStartupArtifactSweepFailureIsNotFatal(t *testing.T) {
	boom := errors.New("disk busy")
	store := &recordingArtifactStore{err: boom}
	log := &logCapture{}

	if err := backend.StartupArtifactSweep(context.Background(), store, nil, nil, log.logf); err != nil {
		t.Fatalf("StartupArtifactSweep returned %v; a sweep failure must be logged, not fatal", err)
	}
	if len(log.lines) != 1 || !strings.Contains(log.lines[0], "disk busy") {
		t.Errorf("log = %v, want one line naming the failure", log.lines)
	}
}

// TestStartupArtifactSweepWithNoStoreIsASkip: a Deps without an ArtifactStore
// cannot reach the composition root (app.Deps.Validate refuses it), but the
// sweep is written so a nil store is a logged skip rather than a panic — the
// same shape the jail sweep takes for a runtime that cannot sweep.
func TestStartupArtifactSweepWithNoStoreIsASkip(t *testing.T) {
	log := &logCapture{}
	if err := backend.StartupArtifactSweep(context.Background(), nil, nil, nil, log.logf); err != nil {
		t.Fatalf("nil store: %v", err)
	}
	if len(log.lines) != 1 || !strings.Contains(log.lines[0], "skipped") {
		t.Errorf("log = %v, want one skip line", log.lines)
	}
}

// --- fixtures ---------------------------------------------------------------

type sweepCall struct{ sandboxes, snapshots []string }

// recordingArtifactStore is the narrow sandbox.ArtifactStore view the sweep needs.
type recordingArtifactStore struct {
	calls []sweepCall
	err   error
}

func (s *recordingArtifactStore) SweepTransient(_ context.Context, sandboxes, snapshots []string) (int, error) {
	s.calls = append(s.calls, sweepCall{
		sandboxes: append([]string(nil), sandboxes...),
		snapshots: append([]string(nil), snapshots...),
	})
	return 0, s.err
}

// logCapture collects the sweep's log lines so a test can assert them.
type logCapture struct{ lines []string }

func (l *logCapture) logf(format string, args ...any) {
	l.lines = append(l.lines, strings.TrimSpace(fmt.Sprintf(format, args...)))
}
