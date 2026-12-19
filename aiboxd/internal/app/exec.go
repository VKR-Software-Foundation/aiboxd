package app

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// ExecProcess runs one command inside an already-ready sandbox.
//
// The readiness guard is the aggregate's, so the rule "only Ready may exec"
// lives in the domain and every caller inherits it rather than re-implementing
// it.
type ExecProcess struct {
	deps Deps
	repo *Repo
}

// NewExecProcess wires the use case against deps and repo.
//
// It panics when deps.validate() fails. An invalid Deps is a programmer error
// at composition-root wiring time, not a runtime condition a caller can act on,
// so it is reported at startup rather than on the first command.
// Deps.validate() rejects any Deps with a nil port or a nil Machines map:
// Runtime, Network, Agent, Artifacts, IDs, Stream and Machines must all be
// non-nil.
func NewExecProcess(deps Deps, repo *Repo) *ExecProcess {
	if err := deps.validate(); err != nil {
		panic(err)
	}
	return &ExecProcess{deps: deps, repo: repo}
}

// resolveMachine is the shared start path for a verb that reaches into a booted
// guest: re-read the aggregate, refuse it by state, then resolve its handle.
//
// It does NOT take the operation lock. A command is not a verb that changes the
// VM, and concurrent commands in one sandbox are ordinary; serializing them would
// let one long `cat` reject every other command. The cost is a race — a stop can
// drop the handle between the read and Machines.Get — and the answer to it is the
// sandbox's STATE, read again here, not the host-side registry detail.
func resolveMachine(deps Deps, repo *Repo, sandboxID string) (ports.Machine, domain.MachineRef, error) {
	var zero domain.MachineRef
	sb, err := repo.Get(sandboxID)
	if err != nil {
		return nil, zero, err
	}

	// The pre-state matrix. A Ready sandbox proceeds; anything else answers with
	// the code the HTTP session routes use, so the client acts on the sandbox
	// rather than on a "machine not found" that names nothing it can do.
	if err := refuseByState(sb, sandboxID); err != nil {
		return nil, zero, err
	}

	ref := sb.MachineRef()
	machine, err := deps.Machines.Get(ref)
	if err != nil {
		// The handle went with a stop that landed after the read above. The
		// aggregate now says what actually happened; answer that. A sandbox that
		// never left Ready has no state to blame, so it keeps the wiring-fault
		// sentinel.
		now, getErr := repo.Get(sandboxID)
		if getErr != nil {
			return nil, zero, getErr
		}
		if refuseErr := refuseByState(now, sandboxID); refuseErr != nil {
			return nil, zero, errors.Join(refuseErr, err)
		}
		return nil, zero, err
	}
	return machine, ref, nil
}

// refuseByState returns the state-typed refusal for a sandbox that cannot serve
// a command right now, or nil when it is Ready.
//
// The table is the same one the HTTP session routes render, so a command and a
// session request on the same sandbox never disagree:
//
//	Ready             → nil
//	Stopped preserved → ErrSandboxStopped        (410: the resume signal)
//	Stopped discarded → ErrSandboxNotResumable   (409: terminal, no retry)
//	Failed            → ErrSandboxNotResumable   (409: nothing to boot)
//	Stopping          → ErrSandboxStopping       (422: transient, retried)
//	Snapshotting      → ErrSandboxSnapshotting   (422: transient, retried)
//	Pending/Booting   → domain.ErrNotReady       (409: not ready yet)
func refuseByState(sb *domain.Sandbox, sandboxID string) error {
	switch sb.State() {
	case domain.StateReady:
		return nil
	case domain.StateStopped:
		if sb.WritablePreserved() {
			return fmt.Errorf("%w: sandbox %q", ErrSandboxStopped, sandboxID)
		}
		return fmt.Errorf("%w: sandbox %q was stopped and its disk discarded", ErrSandboxNotResumable, sandboxID)
	case domain.StateStopping:
		return fmt.Errorf("%w: sandbox %q", ErrSandboxStopping, sandboxID)
	case domain.StateSnapshotting:
		return fmt.Errorf("%w: sandbox %q", ErrSandboxSnapshotting, sandboxID)
	case domain.StateFailed:
		return fmt.Errorf("%w: sandbox %q failed", ErrSandboxNotResumable, sandboxID)
	default:
		return fmt.Errorf("%w: sandbox %q is %v", domain.ErrNotReady, sandboxID, sb.State())
	}
}

func (u *ExecProcess) ExecProcess(ctx context.Context, sandboxID string, cmd ports.Command) (ports.ExecResult, error) {
	machine, ref, err := resolveMachine(u.deps, u.repo, sandboxID)
	if err != nil {
		return ports.ExecResult{}, err
	}
	// The user the container was created as, so an fs/* or cmd/* exec does not
	// silently run as root regardless of the image's USER and -gid-policy.
	cmd = u.deps.Machines.withUser(ref, cmd)
	res, err := u.deps.Agent.Exec(ctx, machine, cmd)
	if err != nil {
		// The guest vanished under the command: a stop reached the VM after the
		// handle was resolved. Report the state, not the transport failure.
		if stateErr := u.stateAfterFailure(sandboxID); stateErr != nil {
			return ports.ExecResult{}, errors.Join(stateErr, err)
		}
	}
	return res, err
}

// stateAfterFailure re-reads the sandbox and returns its state refusal when it
// has left Ready since the command started, or nil when it is still Ready (so
// the adapter's own error is the answer).
func (u *ExecProcess) stateAfterFailure(sandboxID string) error {
	sb, err := u.repo.Get(sandboxID)
	if err != nil {
		return err
	}
	return refuseByState(sb, sandboxID)
}

// Machines maps a MachineRef back to the runtime handle that owns it. It is
// the bridge the aggregate deliberately does not carry: the domain stores an
// opaque ref, and the application keeps the handle.
//
// It also carries the RESOLVED USER each sandbox was created with, for the same
// reason: the domain does not model container identity (gidPolicy is passed
// around rather than stored on the aggregate, create.go:138-140), so the
// resolution happens once during provision and lives here, in the app, beside
// the handle. Exec and RunCommand read it back so that a command runs as the
// user the container was created as.
type Machines struct {
	mu    sync.RWMutex
	byRef map[domain.MachineRef]ports.Machine
	users map[domain.MachineRef]ports.Command
}

func NewMachines() *Machines {
	return &Machines{
		byRef: map[domain.MachineRef]ports.Machine{},
		users: map[domain.MachineRef]ports.Command{},
	}
}

// Put records the handle Boot returned.
func (m *Machines) Put(machine ports.Machine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byRef[machine.Ref()] = machine
}

// Get returns the handle for ref.
func (m *Machines) Get(ref domain.MachineRef) (ports.Machine, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	machine, ok := m.byRef[ref]
	if !ok {
		return nil, domain.ErrMachineNotFound
	}
	return machine, nil
}

// PutUser records the identity ref's container was created with. Only the UID
// and GID fields of cmd are read; the rest are the sandbox's identities, not one
// command's.
func (m *Machines) PutUser(ref domain.MachineRef, cmd ports.Command) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users[ref] = ports.Command{UID: cmd.UID, GID: cmd.GID}
}

// withUser returns cmd carrying the identity ref was created with.
//
// A ref with no recorded user leaves cmd untouched: the zero value is 0:0, so
// an unresolvable entry fails the way the process always ran, as root. Nothing
// is inferred — resolving "which user SHOULD this be" from a config the caller
// does not have would guess at the one thing this fix exists to pin.
func (m *Machines) withUser(ref domain.MachineRef, cmd ports.Command) ports.Command {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[ref]
	if !ok {
		return cmd
	}
	cmd.UID, cmd.GID = u.UID, u.GID
	return cmd
}

// Drop forgets a handle after its machine has been stopped.
func (m *Machines) Drop(ref domain.MachineRef) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byRef, ref)
	delete(m.users, ref)
}
