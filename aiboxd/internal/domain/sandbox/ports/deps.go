package ports

import (
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
)

// ErrMisconfigured is returned when Deps is missing a port.
var ErrMisconfigured = errors.New("misconfigured sandbox use cases")

// Deps is everything the sandbox lifecycle use cases need, injected once at
// wiring time.
//
// It holds ONLY what the lifecycle owns. The command slice's Stream and Control
// and the explicit-snapshot store and snapshot registry belong to the command
// and snapshot slices' Deps, not this struct's: a lifecycle use case that could
// reach a command's stream or a snapshot's disk would be able to grow the
// coupling the split removed.
type Deps struct {
	Runtime Runtime
	Network Network
	// GuestAgent is the lifecycle half of the in-guest control channel:
	// WaitReady, Provision, Resume and Sync. Exec is NOT here — it is
	// ports.ExecAgent, consumed by the command slice.
	//
	// It is one field rather than four so a wiring cannot hand a create a
	// Provision and a resume a different agent: the four verbs are one
	// implementation's promises about one guest.
	GuestAgent GuestAgent
	Artifacts  ArtifactStore
	IDs        IDGenerator
	// Machines maps the opaque ref the aggregate stores back to the runtime
	// handle that owns it. The aggregate deliberately keeps only the ref.
	//
	// It is a port RATHER than the concrete registry so the layering stays one
	// direction (ports below store, never back): a wiring supplies store.Machines,
	// which satisfies this interface, and a use case can read the resolved
	// container identity without importing the store. The four methods are the
	// whole surface a lifecycle use case has ever needed.
	Machines MachineRegistry
	// Sandboxes is the live-sandbox catalogue AND its count: admission asks this
	// port "how many are live", and the create path asks it "is this id taken" and
	// stores the aggregate it built. It is a port, not the repository type, so the
	// use case states the questions rather than the store — and so a create does
	// not lose its duplicate rule and its Put when the store is not a *Repo.
	Sandboxes SandboxRepository
	// Capacity is the operator's admission limit (-max-sandboxes). Its zero
	// value is "unconfigured", which admits everything, so a Deps that does not
	// set it behaves as it did before the limit existed.
	Capacity model.MaxSandboxes
	// Locks serializes the operations that must not interleave on one sandbox:
	// stop, resume and create-under-a-supplied-id. One table for the whole
	// process, shared by every use case, because the lock is a property of the
	// ID and not of the verb.
	//
	// Like Machines it is a port, so a wiring supplies store.Locks and no layer
	// below the use cases depends on the store.
	Locks LockTable
	// Logf is the optional logger for notes that are not failures: today only
	// the stop path's "the guest was not flushed" line, which must be visible
	// without turning a preserved sandbox into a failed one. A nil Logf is the
	// quiet default, so a Deps that does not set it behaves as before.
	Logf func(format string, args ...any)
}

// Validate rejects a half-wired Deps at construction time rather than at the
// first command.
//
// Every use case constructor calls it and panics on a failure: an invalid Deps is
// a programmer error at composition-root wiring time, not a runtime condition a
// caller can act on, so it is reported at startup rather than on the first
// request.
func (d Deps) Validate() error {
	missing := ""
	switch {
	case d.Runtime == nil:
		missing = "Runtime"
	case d.Network == nil:
		missing = "Network"
	case d.GuestAgent == nil:
		missing = "GuestAgent"
	case d.Artifacts == nil:
		missing = "Artifacts"
	case d.IDs == nil:
		missing = "IDs"
	case d.Machines == nil:
		missing = "Machines"
	case d.Sandboxes == nil:
		missing = "Sandboxes"
	case d.Locks == nil:
		// Locks is validated rather than defaulted: a use case that quietly made
		// its own table would not share it with the next one, and the lock would
		// serialize nothing while looking correct.
		missing = "Locks"
	}
	if missing != "" {
		return fmt.Errorf("%w: %s is nil", ErrMisconfigured, missing)
	}
	return nil
}
