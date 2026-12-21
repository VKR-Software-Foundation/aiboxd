package tests

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	_ "unsafe"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

//go:linkname startSnapshotReaper aiboxd/internal/adapters/inbound/cli/daemonrun.startSnapshotReaper
func startSnapshotReaper(ctx context.Context, svc *snapshot.SnapshotService, logw io.Writer, interval time.Duration) func()

// syncBuffer is an io.Writer the reaper goroutine can log into while the test
// reads it: bytes.Buffer is not safe for concurrent use.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newReaperFixture(t *testing.T) (*snapshot.SnapshotService, *fake.SnapshotStore, *snapshot.SnapshotRegistry) {
	t.Helper()
	rec := fake.NewRecorder()
	store := fake.NewSnapshotStore(rec)
	registry := snapshot.NewSnapshotRegistry()
	repo := sandbox.NewRepo()
	deps := snapshot.Deps{
		Deps: sandbox.Deps{
			Runtime:    fake.NewRuntime(rec),
			Network:    fake.NewNetwork(rec),
			GuestAgent: fake.NewAgent(rec),
			Artifacts:  fake.NewArtifactStore(rec),
			IDs:        fake.NewIDs(),
			Machines:   sandbox.NewMachines(),
			Sandboxes:  repo,
			Locks:      sandbox.NewLocks(),
		},
		Snapshots: store,
		Registry:  registry,
	}
	return snapshot.NewSnapshotService(deps, repo), store, registry
}

func seedExpiredSnapshot(store *fake.SnapshotStore, registry *snapshot.SnapshotRegistry, id string) {
	registry.Put(snapshot.Snapshot{
		ID:        id,
		Status:    snapshot.SnapshotStatusCreated,
		ExpiresAt: time.Now().UTC().Add(-time.Hour),
	})
	store.Seed(id, []byte("{}"))
}

func waitUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestStartSnapshotReaperReclaimsOnTickAndStops pins the daemon-lifetime
// reclamation: a seeded expired snapshot's disk is deleted on a tick, and the
// returned stop closure actually stops the goroutine so a snapshot seeded after
// stop is never reclaimed.
func TestStartSnapshotReaperReclaimsOnTickAndStops(t *testing.T) {
	svc, store, registry := newReaperFixture(t)
	const id = "snap-expired"
	seedExpiredSnapshot(store, registry, id)
	if !store.HasSnapshot(id) {
		t.Fatalf("setup: the store does not hold %q before the reaper starts", id)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs syncBuffer
	stop := startSnapshotReaper(ctx, svc, &logs, 5*time.Millisecond)

	waitUntil(t, time.Second, "the expired snapshot's disk to be reclaimed", func() bool {
		return !store.HasSnapshot(id)
	})
	if got := store.Deleted(); !reflect.DeepEqual(got, []string{id}) {
		t.Fatalf("store Delete calls = %v, want [%s]", got, id)
	}

	stop()

	const second = "snap-after-stop"
	seedExpiredSnapshot(store, registry, second)
	time.Sleep(50 * time.Millisecond)
	if !store.HasSnapshot(second) {
		t.Fatal("the reaper reclaimed a snapshot after stop() returned: the goroutine was not stopped")
	}
	if got := store.Deleted(); !reflect.DeepEqual(got, []string{id}) {
		t.Fatalf("store Delete calls after stop = %v, want only [%s]", got, id)
	}
}

// TestStartSnapshotReaperLogsReapErrors pins that a ReapExpired failure is
// written to the provided log writer rather than dropped or returned.
func TestStartSnapshotReaperLogsReapErrors(t *testing.T) {
	svc, store, registry := newReaperFixture(t)
	seedExpiredSnapshot(store, registry, "snap-failing")
	store.DeleteErr = errors.New("disk busy")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logs syncBuffer
	stop := startSnapshotReaper(ctx, svc, &logs, 5*time.Millisecond)
	defer stop()

	waitUntil(t, time.Second, "the reaper to log its ReapExpired error", func() bool {
		return strings.Contains(logs.String(), "snapshot reaper:") &&
			strings.Contains(logs.String(), "disk busy")
	})
}
