package app

import (
	"fmt"
	"sort"
	"sync"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// Deps is everything the use cases need, injected once at wiring time.
type Deps struct {
	Runtime   ports.Runtime
	Network   ports.Network
	Agent     ports.Agent
	Artifacts ports.ArtifactStore
	IDs       ports.IDGenerator
	// Stream starts a command whose output is delivered incrementally. It is
	// separate from Agent because the two have different contracts for the same
	// guest: Exec buffers to completion, Stream forwards as it arrives, and a
	// caller that needs the first cannot use the second.
	Stream ports.ExecStreamer
	// Machines maps the opaque ref the aggregate stores back to the runtime
	// handle that owns it. The domain deliberately keeps only the ref.
	Machines *Machines
	// Sandboxes answers "how many are live", which is the only fact the
	// admission rule needs. It is a port, not the repository type, so the use
	// case states the question rather than the store.
	Sandboxes ports.SandboxCounter
	// Capacity is the operator's admission limit (-max-sandboxes). Its zero
	// value is "unconfigured", which admits everything, so a Deps that does not
	// set it behaves exactly as it did before the limit existed.
	Capacity domain.MaxSandboxes
	// Locks serializes the operations that must not interleave on one sandbox:
	// stop, resume and create-under-a-supplied-id. One table for the whole
	// process, shared by every use case, because the lock is a property of the
	// ID and not of the verb.
	Locks *Locks
	// Snapshots is the explicit-snapshot disk store (ports.SnapshotStore): the
	// Create/Restore/Delete pair the snapshot service and create-from-snapshot
	// use. It is separate from Artifacts because a snapshot outlives the sandbox
	// that produced it and is addressed by its own id.
	Snapshots ports.SnapshotStore
	// Registry is the in-process record of the snapshots that exist. It is a
	// pointer rather than a value because every use case must MUTATE the one
	// table: the service puts a created snapshot, the delete marks it deleted,
	// and create-from-snapshot reads it to decide whether an id names anything.
	// A value copy per use case would be three tables and no agreement.
	Registry *SnapshotRegistry
	// Logf is the optional logger for notes that are not failures: today only
	// the stop path's "the guest was not flushed" line, which must be visible
	// without turning a preserved sandbox into a failed one. A nil Logf is the
	// quiet default, so a Deps that does not set it behaves as before.
	Logf func(format string, args ...any)
}

// validate rejects a half-wired Deps at construction time rather than at the
// first command.
func (d Deps) validate() error {
	missing := ""
	switch {
	case d.Runtime == nil:
		missing = "Runtime"
	case d.Network == nil:
		missing = "Network"
	case d.Agent == nil:
		missing = "Agent"
	case d.Artifacts == nil:
		missing = "Artifacts"
	case d.IDs == nil:
		missing = "IDs"
	case d.Stream == nil:
		missing = "Stream"
	case d.Machines == nil:
		missing = "Machines"
	case d.Sandboxes == nil:
		missing = "Sandboxes"
	case d.Locks == nil:
		// Locks is validated rather than defaulted: a use case that quietly made
		// its own table would not share it with the next one, and the lock would
		// serialize nothing while looking correct.
		missing = "Locks"
	case d.Snapshots == nil:
		missing = "Snapshots"
	case d.Registry == nil:
		// Same reason as Locks: a registry a use case minted for itself would
		// be a second table, and create-from-snapshot would not see what the
		// snapshot service stored.
		missing = "Registry"
	}
	if missing != "" {
		return fmt.Errorf("%w: %s is nil", ErrMisconfigured, missing)
	}
	return nil
}

// Repo is the in-process sandbox catalogue. It is not a port: persistence is
// out of scope, and a use case that needs a saved sandbox takes this type
// explicitly.
type Repo struct {
	mu    sync.RWMutex
	items map[string]*domain.Sandbox
}

// NewRepo returns an empty repository.
func NewRepo() *Repo { return &Repo{items: map[string]*domain.Sandbox{}} }

// Put stores sb under its id.
func (r *Repo) Put(sb *domain.Sandbox) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items[sb.ID()] = sb
}

// Get returns the sandbox with the given id.
func (r *Repo) Get(id string) (*domain.Sandbox, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	sb, ok := r.items[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", domain.ErrSandboxNotFound, id)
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

// Live reports how many sandboxes are stored, satisfying ports.SandboxCounter.
//
// It counts what the repository HOLDS, which is what admission is about: an
// aggregate is Put here when its create succeeded, so the count is the number of
// sandboxes a client can name. A Failed create is never stored, so a boot that fell
// over does not hold a slot.
func (r *Repo) Live() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.items)
}
