package tests

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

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

// channelWriter delivers each Write on a channel so a test can wait for the
// log line deterministically instead of polling a shared buffer.
type channelWriter struct {
	ch chan<- string
}

func (w channelWriter) Write(p []byte) (int, error) {
	w.ch <- string(p)
	return len(p), nil
}

// signalingReaper delegates ReapExpired to the real service and signals on
// done once it returns, so a test can gate its assertions on the tick having
// actually been processed.
type signalingReaper struct {
	svc  *snapshot.SnapshotService
	done chan<- struct{}
}

func (s *signalingReaper) ReapExpired(ctx context.Context) (int, error) {
	n, err := s.svc.ReapExpired(ctx)
	s.done <- struct{}{}
	return n, err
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

// TestStartSnapshotReaperReclaimsOnTickAndStops pins the daemon-lifetime
// reclamation: a seeded expired snapshot's disk is deleted on a tick, and the
// reaper's Stop joins its goroutine so a snapshot seeded after Stop is never
// reclaimed.
func TestStartSnapshotReaperReclaimsOnTickAndStops(t *testing.T) {
	svc, store, registry := newReaperFixture(t)
	const id = "snap-expired"
	seedExpiredSnapshot(store, registry, id)
	if !store.HasSnapshot(id) {
		t.Fatalf("setup: the store does not hold %q before the reaper starts", id)
	}

	ticks := make(chan time.Time, 1)
	reaped := make(chan struct{}, 1)
	reaper := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
		Service: &signalingReaper{svc: svc, done: reaped},
		Logw:    &syncBuffer{},
		Ticks:   ticks,
	})

	ticks <- time.Now()
	select {
	case <-reaped:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the reaper tick to run")
	}
	if store.HasSnapshot(id) {
		t.Fatalf("expired snapshot %q still present after the reaper tick", id)
	}
	if got := store.Deleted(); !reflect.DeepEqual(got, []string{id}) {
		t.Fatalf("store Delete calls = %v, want [%s]", got, id)
	}

	reaper.Stop()
	select {
	case <-reaper.Done():
	default:
		t.Fatal("reaper Stop returned before its goroutine exited")
	}

	const second = "snap-after-stop"
	seedExpiredSnapshot(store, registry, second)
	ticks <- time.Now()
	// Stop joined the goroutine, so nothing consumes the tick and no reap runs.
	if !store.HasSnapshot(second) {
		t.Fatal("the reaper reclaimed a snapshot after Stop returned: the goroutine was not stopped")
	}
	if got := store.Deleted(); !reflect.DeepEqual(got, []string{id}) {
		t.Fatalf("store Delete calls after Stop = %v, want only [%s]", got, id)
	}
}

// TestStartSnapshotReaperLogsReapErrors pins that a ReapExpired failure is
// written to the provided log writer rather than dropped or returned.
func TestStartSnapshotReaperLogsReapErrors(t *testing.T) {
	svc, store, registry := newReaperFixture(t)
	seedExpiredSnapshot(store, registry, "snap-failing")
	store.DeleteErr = errors.New("disk busy")

	ticks := make(chan time.Time, 1)
	logs := make(chan string, 2)
	reaper := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
		Service: svc,
		Logw:    channelWriter{ch: logs},
		Ticks:   ticks,
	})
	defer reaper.Stop()

	ticks <- time.Now()
	select {
	case got := <-logs:
		if !strings.Contains(got, "snapshot reaper:") || !strings.Contains(got, "disk busy") {
			t.Fatalf("reaper log = %q, want snapshot reaper error naming disk busy", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the reaper to log its ReapExpired error")
	}
}
