package model

import "fmt"

// State is the lifecycle of a sandbox. The table in transitions (state.go) is
// the only authority on which moves are legal; nothing may mutate State
// directly.
type State int

const (
	StatePending State = iota
	StateBooting
	StateReady
	StateStopping
	StateStopped
	StateFailed
	// StateSnapshotting is the step between Stopping and Stopped in which the
	// writable rootfs is captured so the sandbox can be resumed later. It is
	// a state and not a flag because it is observable: a client that asks
	// while it runs gets 422 sandbox_snapshotting and retries, rather than
	// racing a boot against a half-copied disk.
	StateSnapshotting
)

func (s State) String() string {
	switch s {
	case StatePending:
		return "pending"
	case StateBooting:
		return "booting"
	case StateReady:
		return "ready"
	case StateStopping:
		return "stopping"
	case StateStopped:
		return "stopped"
	case StateFailed:
		return "failed"
	case StateSnapshotting:
		return "snapshotting"
	default:
		return "unknown"
	}
}

// transitions is the legal-move table:
//
//	Pending     → Booting | Failed
//	Booting     → Ready | Stopping | Failed
//	Ready       → Stopping | Snapshotting | Failed
//	Stopping    → Stopped | Failed
//	Snapshotting→ Stopped | Failed
//	Stopped     → Booting
//	Failed      → nil
//
// Stopped → Booting is the RESUME move, and it is what replaced the old rule
// that a stopped sandbox is terminal: a stopped route now answers 410/422 so
// the SDK's withResume retries, which turned "the SDK retries 410" from a wall
// into the contract. Each Stopped → Booting move
// advances the sandbox's session epoch (NewSession), so the wire session id
// describes one boot rather than one name.
//
// Failed is the only terminal state.
var transitions = map[State][]State{
	StatePending:      {StateBooting, StateFailed},
	StateBooting:      {StateReady, StateStopping, StateFailed},
	StateReady:        {StateStopping, StateSnapshotting, StateFailed},
	StateStopping:     {StateStopped, StateFailed},
	StateSnapshotting: {StateStopped, StateFailed},
	StateStopped:      {StateBooting},
	StateFailed:       nil,
}

// CanTransition reports whether from → to is a legal move.
func CanTransition(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// TransitionError is returned for an illegal move and carries both ends so a
// caller can log or retry without re-reading the aggregate.
type TransitionError struct {
	From State
	To   State
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("%v: %v → %v", ErrInvalidTransition, e.From, e.To)
}

func (e *TransitionError) Unwrap() error { return ErrInvalidTransition }
