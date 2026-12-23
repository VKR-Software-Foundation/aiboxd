package usecase

import (
	"sync"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
)

// capacityGuard serializes a live reload of an admission limit against the
// admit checks that read it. Each use case carries its own copy of Deps, so the
// guard sits beside the limit it protects rather than on the shared ports.
type capacityGuard struct {
	mu sync.RWMutex
}

func (g *capacityGuard) set(deps *ports.Deps, capacity model.MaxSandboxes) {
	g.mu.Lock()
	deps.Capacity = capacity
	g.mu.Unlock()
}

func (g *capacityGuard) get(deps *ports.Deps) model.MaxSandboxes {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return deps.Capacity
}

// SetCapacity replaces the admission limit for subsequent creates.
func (c *CreateSandbox) SetCapacity(capacity model.MaxSandboxes) {
	c.cap.set(&c.deps, capacity)
}

func (c *CreateSandbox) capacity() model.MaxSandboxes {
	return c.cap.get(&c.deps)
}

// SetCapacity replaces the admission limit for subsequent forks.
func (u *ForkSandbox) SetCapacity(capacity model.MaxSandboxes) {
	u.cap.set(&u.deps, capacity)
}

func (u *ForkSandbox) capacity() model.MaxSandboxes {
	return u.cap.get(&u.deps)
}
