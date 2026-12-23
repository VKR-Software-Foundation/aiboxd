package store

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"aiboxd/internal/domain/snapshot/model"
	"aiboxd/internal/shared/kernel"
)

// ErrSnapshotNotFound names a snapshot-scoped lookup with no snapshot. It is
// raised by the registry (a deleted or never-created id) and by the service (a
// delete of an id that is gone).
//
// It is the kernel's value, aliased and not redeclared: the sandbox slice states
// the same fact, and the two must be one value or errors.Is stops matching across
// the boundary. See internal/shared/kernel/snapshot_not_found.go for why neither
// slice can own it.
//
// The HTTP layer renders it as 410 snapshot_not_found ONLY on the
// snapshot-scoped routes. On a sandbox route the resume signal is
// sandbox.ErrSandboxStopped instead, because the fact a client can act on is
// "the sandbox stopped", not "a snapshot vanished".
var ErrSnapshotNotFound = kernel.ErrSnapshotNotFound

// SnapshotRegistry is the in-process record of the explicit snapshots that exist.
//
// It is the AUTHORITY on whether an id names a snapshot a client may see: the
// store answers "is there a disk", the registry answers "may this id be named".
// A deleted record is retained as DELETED rather than removed, so the delete
// response can describe what it deleted and a second delete can answer
// ErrSnapshotNotFound from the same table instead of from a missing directory.
//
// Every method takes the mutex: a snapshot session, a delete and a
// create-from-snapshot run on different requests and may be concurrent.
type SnapshotRegistry struct {
	mu       sync.RWMutex
	byID     map[string]model.Snapshot
	onChange func()
	nowFn    func() time.Time
}

// RegistryOption configures a SnapshotRegistry at construction time.
type RegistryOption func(*SnapshotRegistry)

// WithClock installs the clock used for expiry checks and MarkDeleted
// timestamps. A nil function means time.Now.
func WithClock(fn func() time.Time) RegistryOption {
	return func(r *SnapshotRegistry) { r.nowFn = fn }
}

// NewSnapshotRegistry returns an empty registry.
func NewSnapshotRegistry(opts ...RegistryOption) *SnapshotRegistry {
	r := &SnapshotRegistry{byID: map[string]model.Snapshot{}}
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// SetOnChange installs the hook run after each successful Put and MarkDeleted.
// It is invoked outside the registry lock.
func (r *SnapshotRegistry) SetOnChange(fn func()) {
	r.mu.Lock()
	r.onChange = fn
	r.mu.Unlock()
}

// Now reads the registry's clock. It is the one time source the snapshot
// slice uses for timestamps and expiry checks.
func (r *SnapshotRegistry) Now() time.Time {
	r.mu.RLock()
	fn := r.nowFn
	r.mu.RUnlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

// now is the package-internal alias for Now.
func (r *SnapshotRegistry) now() time.Time { return r.Now() }

// Put stores s under its id, overwriting any previous record. A value, not a
// pointer: the map is the shared state and a caller holding a reference to a
// stored struct could mutate the table without the lock.
func (r *SnapshotRegistry) Put(s model.Snapshot) {
	r.mu.Lock()
	r.byID[s.ID] = s
	hook := r.onChange
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// Records returns every stored record, including deleted and expired ones,
// sorted by id.
func (r *SnapshotRegistry) Records() []model.Snapshot {
	r.mu.RLock()
	out := make([]model.Snapshot, 0, len(r.byID))
	for _, s := range r.byID {
		out = append(out, s)
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Load restores records atomically: every record is validated first and a
// refused load applies nothing.
func (r *SnapshotRegistry) Load(records []model.Snapshot) error {
	next := make(map[string]model.Snapshot, len(records))
	for _, s := range records {
		if err := kernel.ValidateSnapshotID(s.ID); err != nil {
			return fmt.Errorf("snapshot record %q: %w", s.ID, err)
		}
		if s.Status != model.SnapshotStatusCreated && s.Status != model.SnapshotStatusDeleted {
			return fmt.Errorf("snapshot record %q has unknown status %q", s.ID, s.Status)
		}
		next[s.ID] = s
	}
	r.mu.Lock()
	r.byID = next
	r.mu.Unlock()
	return nil
}

// expired reports whether s has a non-zero retention deadline that has passed.
// A zero deadline means no expiry.
//
// It is the KERNEL rule, not a local one: the reaper and a delete re-check expiry
// on a record they re-read under the snapshot lock, and the three must agree or a
// snapshot can be hidden here while still reclaimed there.
func expired(s model.Snapshot, now time.Time) bool {
	return kernel.SnapshotExpired(s.ExpiresAt, now)
}

// Expired returns the ids of the created snapshots whose retention deadline has
// passed at now, in ID order. It is the reaper's work list: a deleted,
// unexpired or zero-deadline record is not a candidate, and the caller still
// re-reads each record under its snapshot lock before reclaiming it.
func (r *SnapshotRegistry) Expired(now time.Time) []string {
	r.mu.RLock()
	out := make([]string, 0, len(r.byID))
	for _, s := range r.byID {
		if s.Status == model.SnapshotStatusCreated && expired(s, now) {
			out = append(out, s.ID)
		}
	}
	r.mu.RUnlock()
	sort.Strings(out)
	return out
}

// Get returns a created, unexpired snapshot. A missing, deleted or expired one
// is ErrSnapshotNotFound: a client is never handed a record the disk behind it
// no longer matches or that its retention deadline has passed.
func (r *SnapshotRegistry) Get(id string) (model.Snapshot, error) {
	s, ok := r.get(id)
	if !ok || s.Status != model.SnapshotStatusCreated || expired(s, r.now()) {
		return model.Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	return s, nil
}

// GetIncludingDeleted returns any record, deleted or not. It is the delete
// response's reader: the answer to "what did I just delete" has to include the
// record that was just marked.
func (r *SnapshotRegistry) GetIncludingDeleted(id string) (model.Snapshot, error) {
	s, ok := r.get(id)
	if !ok {
		return model.Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	return s, nil
}

func (r *SnapshotRegistry) get(id string) (model.Snapshot, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.byID[id]
	return s, ok
}

// List returns the created, unexpired snapshots in ID order.
//
// Sorted by id rather than by insertion: the list response must be stable across
// calls and across map iteration, and an insertion order would need a sequence
// nobody reads.
func (r *SnapshotRegistry) List() ([]model.Snapshot, error) {
	now := r.now()
	r.mu.RLock()
	out := make([]model.Snapshot, 0, len(r.byID))
	for _, s := range r.byID {
		if s.Status == model.SnapshotStatusCreated && !expired(s, now) {
			out = append(out, s)
		}
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Live returns the ids of the created, unexpired snapshots, in the same order
// List uses. It is what a caller that only needs NAMES — a sweep's keep set —
// should read.
func (r *SnapshotRegistry) Live() ([]string, error) {
	all, err := r.List()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(all))
	for i, s := range all {
		out[i] = s.ID
	}
	return out, nil
}

// MarkDeleted moves id to the deleted status and returns the record as it now
// stands. A missing id is ErrSnapshotNotFound.
func (r *SnapshotRegistry) MarkDeleted(id string) (model.Snapshot, error) {
	now := r.now()
	r.mu.Lock()
	s, ok := r.byID[id]
	if !ok {
		r.mu.Unlock()
		return model.Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	s.Status = model.SnapshotStatusDeleted
	s.UpdatedAt = now.UTC()
	r.byID[id] = s
	hook := r.onChange
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	return s, nil
}
