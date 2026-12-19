package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// TestLocksSerializeSameID: two holders of the same id never overlap, a
// different id is never blocked by it, and Acquire honours context
// cancellation so a client that hangs up is not wedged behind a lock.
func TestLocksSerializeSameID(t *testing.T) {
	locks := NewLocks()
	ctx := context.Background()

	release1, err := locks.Acquire(ctx, "sb-1")
	if err != nil {
		t.Fatalf("Acquire(sb-1): %v", err)
	}

	var held atomic.Bool
	holding := make(chan struct{})
	otherDone := make(chan struct{})
	go func() {
		release2, err := locks.Acquire(ctx, "sb-1")
		if err != nil {
			close(otherDone)
			return
		}
		held.Store(true)
		close(holding)
		release2()
		close(otherDone)
	}()

	// The second holder must NOT get in while the first holds it.
	select {
	case <-holding:
		t.Fatal("two holders of the same sandbox id overlapped")
	case <-time.After(50 * time.Millisecond):
	}

	// A different id is independent, so the daemon does not serialize every
	// sandbox behind one lock.
	otherRelease, err := locks.Acquire(ctx, "sb-2")
	if err != nil {
		t.Fatalf("Acquire(sb-2) while sb-1 is held: %v", err)
	}
	otherRelease()

	release1()
	<-otherDone
	if !held.Load() {
		t.Fatal("the second holder never acquired after release")
	}

	// Cancellation: a waiter that gives up must fail, not slip through.
	release3, err := locks.Acquire(ctx, "sb-3")
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := locks.Acquire(cctx, "sb-3"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Acquire under an expired context = %v, want DeadlineExceeded", err)
	}
	release3()

	// After every holder left, the entry is refcounted away rather than
	// leaked: a fresh acquire succeeds and the map is empty once released.
	release4, err := locks.Acquire(ctx, "sb-3")
	if err != nil {
		t.Fatalf("Acquire after cancellation: %v", err)
	}
	release4()
	if n := locks.len(); n != 0 {
		t.Fatalf("locks map holds %d entries after every release, want 0", n)
	}
}

// TestLocksConcurrentSameID is the counted version: N goroutines, one id, and
// the observed maximum concurrency is 1.
func TestLocksConcurrentSameID(t *testing.T) {
	locks := NewLocks()
	var inFlight, maxSeen atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := locks.Acquire(context.Background(), "sb-1")
			if err != nil {
				t.Errorf("Acquire: %v", err)
				return
			}
			n := inFlight.Add(1)
			for {
				cur := maxSeen.Load()
				if n <= cur || maxSeen.CompareAndSwap(cur, n) {
					break
				}
			}
			inFlight.Add(-1)
			release()
		}()
	}
	wg.Wait()
	if got := maxSeen.Load(); got != 1 {
		t.Fatalf("max concurrency on one id = %d, want 1", got)
	}
}

// TestMachinesConcurrentAccess exercises the map under -race: Put/Get/Drop/
// withUser/PutUser from many goroutines. It fails only as a race (or a panic
// from a concurrent map write), which is the defect it exists for.
func TestMachinesConcurrentAccess(t *testing.T) {
	m := NewMachines()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ref := domain.MachineRef(i + 1)
			m.Put(fakeMachine{ref: ref})
			m.PutUser(ref, ports.Command{UID: 1000, GID: 1000})
			_, _ = m.Get(ref)
			_ = m.withUser(ref, ports.Command{Path: "/bin/true"})
			m.Drop(ref)
		}(i)
	}
	wg.Wait()
	if _, err := m.Get(domain.MachineRef(1)); !errors.Is(err, domain.ErrMachineNotFound) {
		t.Fatalf("Get after Drop = %v, want ErrMachineNotFound", err)
	}
}

type fakeMachine struct{ ref domain.MachineRef }

func (f fakeMachine) Ref() domain.MachineRef          { return f.ref }
func (f fakeMachine) ConsoleLogs() []string           { return nil }
func (f fakeMachine) VsockPath() string               { return "" }
func (f fakeMachine) GuestNetwork() domain.Attachment { return domain.Attachment{} }

var _ ports.Machine = fakeMachine{}
