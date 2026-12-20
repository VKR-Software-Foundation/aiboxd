package snapshot

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// creationMethodSnapshot is the only creation path this backend has.
const creationMethodSnapshot = "snapshot"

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
	mu   sync.RWMutex
	byID map[string]Snapshot
}

// NewSnapshotRegistry returns an empty registry.
func NewSnapshotRegistry() *SnapshotRegistry {
	return &SnapshotRegistry{byID: map[string]Snapshot{}}
}

// Put stores s under its id, overwriting any previous record. A value, not a
// pointer: the map is the shared state and a caller holding a reference to a
// stored struct could mutate the table without the lock.
func (r *SnapshotRegistry) Put(s Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byID[s.ID] = s
}

// Get returns a created snapshot. A missing or deleted one is
// ErrSnapshotNotFound: a client is never handed a record the disk behind it no
// longer matches.
func (r *SnapshotRegistry) Get(id string) (Snapshot, error) {
	s, ok := r.get(id)
	if !ok || s.Status != SnapshotStatusCreated {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	return s, nil
}

// GetIncludingDeleted returns any record, deleted or not. It is the delete
// response's reader: the answer to "what did I just delete" has to include the
// record that was just marked.
func (r *SnapshotRegistry) GetIncludingDeleted(id string) (Snapshot, error) {
	s, ok := r.get(id)
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	return s, nil
}

func (r *SnapshotRegistry) get(id string) (Snapshot, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.byID[id]
	return s, ok
}

// List returns the created snapshots in ID order.
//
// Sorted by id rather than by insertion: the list response must be stable across
// calls and across map iteration, and an insertion order would need a sequence
// nobody reads.
func (r *SnapshotRegistry) List() ([]Snapshot, error) {
	r.mu.RLock()
	out := make([]Snapshot, 0, len(r.byID))
	for _, s := range r.byID {
		if s.Status == SnapshotStatusCreated {
			out = append(out, s)
		}
	}
	r.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Live returns the ids of the created snapshots, in the same order List uses. It
// is what a caller that only needs NAMES — a sweep's keep set — should read.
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
func (r *SnapshotRegistry) MarkDeleted(id string) (Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byID[id]
	if !ok {
		return Snapshot{}, fmt.Errorf("%w: %q", ErrSnapshotNotFound, id)
	}
	s.Status = SnapshotStatusDeleted
	s.UpdatedAt = time.Now().UTC()
	r.byID[id] = s
	return s, nil
}
