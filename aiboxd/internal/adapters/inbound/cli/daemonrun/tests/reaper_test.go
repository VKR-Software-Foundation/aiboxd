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
	reaper, err := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
		Service:  &signalingReaper{svc: svc, done: reaped},
		Logw:     &syncBuffer{},
		Interval: time.Hour,
		NewTicker: func(time.Duration) (<-chan time.Time, func()) {
			return ticks, func() {}
		},
	})
	if err != nil {
		t.Fatalf("StartSnapshotReaper: %v", err)
	}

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
	reaper, err := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
		Service:  svc,
		Logw:     channelWriter{ch: logs},
		Interval: time.Hour,
		NewTicker: func(time.Duration) (<-chan time.Time, func()) {
			return ticks, func() {}
		},
	})
	if err != nil {
		t.Fatalf("StartSnapshotReaper: %v", err)
	}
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

// TestStartSnapshotReaperDefaultsNonPositiveInterval pins that a zero or
// negative interval is replaced by the production default (time.Minute) rather
// than reaching time.NewTicker and panicking, while a positive interval is
// passed through unchanged.
func TestStartSnapshotReaperDefaultsNonPositiveInterval(t *testing.T) {
	cases := []struct {
		name     string
		interval time.Duration
		want     time.Duration
	}{
		{name: "zero", interval: 0, want: time.Minute},
		{name: "negative", interval: -time.Second, want: time.Minute},
		{name: "positive", interval: 5 * time.Second, want: 5 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := newReaperFixture(t)
			gotInterval := make(chan time.Duration, 1)
			ticks := make(chan time.Time)
			reaper, err := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
				Service:  svc,
				Logw:     &syncBuffer{},
				Interval: tc.interval,
				NewTicker: func(d time.Duration) (<-chan time.Time, func()) {
					gotInterval <- d
					return ticks, func() {}
				},
			})
			if err != nil {
				t.Fatalf("StartSnapshotReaper: %v", err)
			}
			select {
			case got := <-gotInterval:
				if got != tc.want {
					t.Errorf("ticker interval = %v, want %v", got, tc.want)
				}
			case <-time.After(time.Second):
				t.Fatal("StartSnapshotReaper never constructed its ticker")
			}
			reaper.Stop()
		})
	}
}

// TestStartSnapshotReaperAcceptsZeroIntervalWithDefaultTicker pins that the
// default time.Ticker path does not panic when Interval is zero.
func TestStartSnapshotReaperAcceptsZeroIntervalWithDefaultTicker(t *testing.T) {
	svc, _, _ := newReaperFixture(t)
	reaper, err := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
		Service: svc,
		Logw:    &syncBuffer{},
	})
	if err != nil {
		t.Fatalf("StartSnapshotReaper: %v", err)
	}
	reaper.Stop()
	select {
	case <-reaper.Done():
	default:
		t.Fatal("reaper Stop returned before its goroutine exited")
	}
}

// TestStartSnapshotReaperRefusesNilService pins that a nil service is reported
// as an error instead of panicking in the reaper goroutine.
func TestStartSnapshotReaperRefusesNilService(t *testing.T) {
	builtTicker := false
	reaper, err := daemonrun.StartSnapshotReaper(context.Background(), daemonrun.SnapshotReaperConfig{
		Logw:     &syncBuffer{},
		Interval: time.Minute,
		NewTicker: func(time.Duration) (<-chan time.Time, func()) {
			builtTicker = true
			return make(chan time.Time), func() {}
		},
	})
	if err == nil {
		t.Fatal("StartSnapshotReaper with a nil Service returned no error")
	}
	if reaper != nil {
		t.Fatalf("StartSnapshotReaper with a nil Service returned %v, want nil", reaper)
	}
	if builtTicker {
		t.Fatal("StartSnapshotReaper constructed a ticker before refusing the nil Service")
	}
}
