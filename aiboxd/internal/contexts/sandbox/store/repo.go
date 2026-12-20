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

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
)

// Repo is the in-process sandbox catalogue. It is not a port: persistence is
// out of scope, and a use case that needs a saved sandbox takes this type
// explicitly.
type Repo struct {
	mu    sync.RWMutex
	items map[string]*model.Sandbox
}

// NewRepo returns an empty repository.
func NewRepo() *Repo { return &Repo{items: map[string]*model.Sandbox{}} }

// Put stores sb under its id.
func (r *Repo) Put(sb *model.Sandbox) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[sb.ID()] = sb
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
