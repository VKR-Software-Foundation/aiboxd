package store

import (
	"sync"

	"aiboxd/internal/contexts/sandbox/model"
	"aiboxd/internal/contexts/sandbox/ports"
)

// Machines maps a MachineRef back to the runtime handle that owns it. It is
// the bridge the aggregate deliberately does not carry: the aggregate stores an
// opaque ref, and the application keeps the handle.
//
// It also carries the RESOLVED USER each sandbox was created with, for the same
// reason: the aggregate does not model container identity (gidPolicy is passed to
// provision and on to the guest spec rather than stored on the aggregate), so the
// resolution happens once during provision and lives here. Exec and RunCommand
// read it back so that a command runs as the user the container was created as.
//
// The identity type itself is ports.UserIDs, so the use cases and this registry
// name ONE type and the port stays the only thing the layers above see.
type Machines struct {
	mu    sync.RWMutex
	byRef map[model.MachineRef]ports.Machine
	users map[model.MachineRef]ports.UserIDs
}

// NewMachines returns an empty registry.
func NewMachines() *Machines {
	return &Machines{
		byRef: map[model.MachineRef]ports.Machine{},
		users: map[model.MachineRef]ports.UserIDs{},
	}
}

// Put records the handle Boot returned.
func (m *Machines) Put(machine ports.Machine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byRef[machine.Ref()] = machine
}

// Get returns the handle for ref.
func (m *Machines) Get(ref model.MachineRef) (ports.Machine, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	machine, ok := m.byRef[ref]
	if !ok {
		return nil, model.ErrMachineNotFound
	}
	return machine, nil
}

// PutUser records the identity ref's container was created with.
func (m *Machines) PutUser(ref model.MachineRef, ids ports.UserIDs) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users[ref] = ids
}

// User returns the identity ref's container was created with, and whether one was
// recorded.
//
// A false second return means nothing was resolved for this ref: the caller's
// zero value (0:0, root) is then the answer, by the same rule the old WithUser
// stated — nothing is inferred, because resolving "which user SHOULD this be"
// from a config the caller does not have would guess at the one thing the fix
// exists to pin.
func (m *Machines) User(ref model.MachineRef) (ports.UserIDs, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[ref]
	return u, ok
}

// Drop forgets a handle after its machine has been stopped.
func (m *Machines) Drop(ref model.MachineRef) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byRef, ref)
	delete(m.users, ref)
}

// Compile-time proof that the concrete registry is the port Deps takes: a method
// that drifts on either side is a build failure here rather than a surprise at
// wiring time.
var _ ports.MachineRegistry = (*Machines)(nil)
