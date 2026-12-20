package fake

import (
	"aiboxd/internal/contexts/sandbox"
	"fmt"
	"sync"
)

// IDs mints sequential ids: sb-1, sb-2, ... and snap-1, snap-2, ...
type IDs struct {
	mu       sync.Mutex
	next     int
	nextSnap int
}

// NewIDs returns a generator whose first id is sb-1 and first snapshot snap-1.
func NewIDs() *IDs { return &IDs{next: 1, nextSnap: 1} }

func (g *IDs) NewID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := fmt.Sprintf("sb-%d", g.next)
	g.next++
	return id
}

// NewSnapshotID mints snap-1, snap-2, ... from its own counter: a snapshot id
// is never a sandbox id, so sharing a counter would make the two sequences
// depend on each other for no reason.
func (g *IDs) NewSnapshotID() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := fmt.Sprintf("snap-%d", g.nextSnap)
	g.nextSnap++
	return id
}

var _ sandbox.IDGenerator = (*IDs)(nil)
