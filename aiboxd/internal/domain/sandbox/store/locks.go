package store

import (
	"context"
	"fmt"
	"sync"

	"aiboxd/internal/domain/sandbox/ports"
)

// Compile-time proof that the concrete lock table is the port Deps takes.
var _ ports.LockTable = (*Locks)(nil)

// Locks serializes the operations that must not interleave on ONE sandbox:
// stop (snapshot + teardown) versus resume (boot from the snapshot it left),
// and any future verb with the same shape.
//
// It is per-ID and refcounted. One mutex per id rather than one for the whole
// map, because two sandboxes stopping at once must not queue behind each other;
// refcounted rather than retained forever, because the id space is whatever a
// client names and a map that only grows is a leak with an attacker-controlled
// key (the create route accepts an arbitrary name).
type Locks struct {
	mu   sync.Mutex
	held map[string]*idLock

	// onWait, when non-nil, is called by Acquire immediately before it blocks
	// on a contended id. It must not block.
	onWait func(sandboxID string)
}

// idLock is one id's mutex plus the number of holders that have a reference to
// it. The count includes waiters, so an entry is only deleted when the last
// holder OR waiter has left.
type idLock struct {
	sem  chan struct{}
	refs int
}

// LocksOption configures a Locks table at construction time.
type LocksOption func(*Locks)

// WithWaitObserver installs an observer invoked immediately before Acquire
// blocks on a contended id. It must not block.
func WithWaitObserver(fn func(sandboxID string)) LocksOption {
	return func(l *Locks) { l.onWait = fn }
}

// NewLocks returns an empty lock table.
func NewLocks(opts ...LocksOption) *Locks {
	l := &Locks{held: map[string]*idLock{}}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

// Acquire takes the lock for sandboxID and returns its release. The returned
// function is idempotent — a caller that defers it AND releases early does not
// panic or release a lock held by someone else.
//
// The wait is context-aware: Acquire returns ctx.Err() when ctx ends while
// waiting, so a client that hangs up does not keep a handler parked behind a
// long stop.
func (l *Locks) Acquire(ctx context.Context, sandboxID string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entry := l.retain(sandboxID)

	select {
	case entry.sem <- struct{}{}:
	default:
		if l.onWait != nil {
			l.onWait(sandboxID)
		}
		select {
		case entry.sem <- struct{}{}:
		case <-ctx.Done():
			// The waiter gave up before it got in: it never put a token in the
			// channel, so it owes only the reference.
			l.drop(sandboxID, entry)
			return nil, ctx.Err()
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			<-entry.sem
			l.drop(sandboxID, entry)
		})
	}, nil
}

// Held reports how many ids have a live or waiting holder.
//
// It exists for the leak checks: a table that retained an entry after every
// release is the failure the refcount is written to avoid, and the way to see it
// from outside is to count. It is a diagnostic, not a control — nothing in the
// locking path reads it.
func (l *Locks) Held() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.held)
}

// retain returns the entry for id, creating it if needed, and takes one
// reference.
func (l *Locks) retain(id string) *idLock {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.held[id]
	if !ok {
		e = &idLock{sem: make(chan struct{}, 1)}
		l.held[id] = e
	}
	e.refs++
	return e
}

// drop releases one reference, deleting the entry when the last one goes. The
// entry is deleted under the same critical section that observes the zero, so
// a fresh Acquire for the same id either sees the old entry or creates the new
// one — never a merge of the two.
func (l *Locks) drop(id string, e *idLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cur, ok := l.held[id]
	if !ok || cur != e {
		panic(fmt.Sprintf("sandbox.store.Locks: release of %q without a matching acquire", id))
	}
	e.refs--
	if e.refs == 0 {
		delete(l.held, id)
	}
}
