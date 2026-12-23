// Package store holds the in-process adapters a sandbox lifecycle use case is
// wired against: the aggregate catalogue (Repo and its counter), the machine
// registry that maps a recorded ref back to the runtime handle, and the
// per-id lock table that serializes stop, resume and create under one id.
//
// They implement the ports (SandboxRepository, SandboxCounter) and are injected
// through Deps; none of them is a port itself. The package may import the model
// and the ports, and nothing else from this module.
package store

import (
	"fmt"
	"sort"
	"sync"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
)

// Repo is the in-process sandbox catalogue. Durable persistence lives outside
// the domain: an on-change hook installed by the state adapter saves Records(),
// and startup restores loaded aggregates through Put.
type Repo struct {
	mu        sync.RWMutex
	items     map[string]*model.Sandbox
	onChange  func()
	observers []func(*model.Sandbox)
}

// NewRepo returns an empty repository.
func NewRepo() *Repo { return &Repo{items: map[string]*model.Sandbox{}} }

// SetOnChange installs the hook run after every stored sandbox changes and
// after each Put. It is invoked outside the repo and sandbox locks.
func (r *Repo) SetOnChange(fn func()) {
	r.mu.Lock()
	r.onChange = fn
	items := make([]*model.Sandbox, 0, len(r.items))
	for _, sb := range r.items {
		items = append(items, sb)
	}
	r.mu.Unlock()
	for _, sb := range items {
		r.bind(sb)
	}
}

// AddOnChange registers an observer that receives the sandbox that changed. It
// runs alongside the persistence hook installed by SetOnChange, outside the
// repo and sandbox locks, on every Put and successful mutation; a refused
// mutation fires neither.
func (r *Repo) AddOnChange(fn func(*model.Sandbox)) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.observers = append(r.observers, fn)
	items := make([]*model.Sandbox, 0, len(r.items))
	for _, sb := range r.items {
		items = append(items, sb)
	}
	r.mu.Unlock()
	for _, sb := range items {
		r.bind(sb)
	}
}

func (r *Repo) bind(sb *model.Sandbox) {
	sb.SetOnChange(func() { r.notifySandbox(sb) })
}

func (r *Repo) notifySandbox(sb *model.Sandbox) {
	r.mu.RLock()
	fn := r.onChange
	observers := append([]func(*model.Sandbox){}, r.observers...)
	r.mu.RUnlock()
	if fn != nil {
		fn()
	}
	for _, observer := range observers {
		observer(sb)
	}
}

// Put stores sb under its id, attaches the repo's hook to it and notifies
// after releasing the lock.
func (r *Repo) Put(sb *model.Sandbox) {
	r.bind(sb)
	r.mu.Lock()
	r.items[sb.ID()] = sb
	r.mu.Unlock()
	r.notifySandbox(sb)
}

// PutIfAbsent stores sb under its id ONLY when no aggregate is held there,
// returning true when it was stored and false when the id was already taken.
// The check and the insert are one critical section, so two writers naming the
// same id cannot both succeed: the second is refused before it can replace (or,
// on a failure path, purge) the first one's disk.
func (r *Repo) PutIfAbsent(sb *model.Sandbox) bool {
	r.bind(sb)
	r.mu.Lock()
	if _, ok := r.items[sb.ID()]; ok {
		r.mu.Unlock()
		return false
	}
	r.items[sb.ID()] = sb
	r.mu.Unlock()
	r.notifySandbox(sb)
	return true
}

// Delete removes the aggregate held under id and notifies after releasing the
// lock, exactly like Put: the persistence hook installed by SetOnChange must
// observe the removal so the on-disk manifest stops naming the sandbox.
//
// An id that is not held returns a wrapped ErrSandboxNotFound and fires nothing.
func (r *Repo) Delete(id string) error {
	r.mu.Lock()
	sb, ok := r.items[id]
	if ok {
		delete(r.items, id)
	}
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %q", model.ErrSandboxNotFound, id)
	}
	r.notifySandbox(sb)
	return nil
}

// Get returns the sandbox with the given id.
func (r *Repo) Get(id string) (*model.Sandbox, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	sb, ok := r.items[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", model.ErrSandboxNotFound, id)
	}
	return sb, nil
}

// IDs returns the stored ids, sorted, for diagnostics.
func (r *Repo) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.items))
	for id := range r.items {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Records returns a snapshot of every stored sandbox, sorted by id.
func (r *Repo) Records() []model.Record {
	r.mu.RLock()
	items := make([]*model.Sandbox, 0, len(r.items))
	for _, sb := range r.items {
		items = append(items, sb)
	}
	r.mu.RUnlock()
	out := make([]model.Record, 0, len(items))
	for _, sb := range items {
		out = append(out, sb.Record())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Live reports how many sandboxes are stored, satisfying SandboxCounter (and so
// the embedded half of SandboxRepository).
//
// It counts what the repository HOLDS, which is what admission is about: an
// aggregate is Put here when its create succeeded, so the count is the number of
// sandboxes a client can name. A create that failed CLEANLY is not stored, so a
// boot that fell over holds no slot — but a failure that left a VMM alive IS
// stored as a Failed aggregate (create.go fail), deliberately: that process is
// still running and the record is the only way to name it again.
func (r *Repo) Live() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.items)
}

// Compile-time proof that the concrete catalogue is the interface the use cases
// take. A method that drifts on either side is a build failure here rather than a
// surprise at wiring time.
var _ ports.SandboxRepository = (*Repo)(nil)
