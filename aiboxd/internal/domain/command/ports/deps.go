package ports

import (
	"errors"
	"fmt"

	"aiboxd/internal/domain/sandbox"
)

// ErrMisconfigured is the wiring-fault sentinel the command slice raises. It is
// a DISTINCT value by decision: a slice reports what IT was handed, and a caller
// matching on the command half must not silently match a lifecycle failure.
var ErrMisconfigured = errors.New("command misconfigured")

// ErrNoExecID refuses a signal for a command that has no guest exec key bound
// yet. Signalling with an empty id would address every process in the container
// (agent.pb.go:369-372), so the refusal is a sentinel the adapter can map.
var ErrNoExecID = errors.New("command has no exec id bound")

// Deps is everything the command verbs need, injected once at wiring time.
//
// It EMBEDS sandbox.Deps rather than restating its fields, for the same reason
// the composition root sets one struct and every use case — here and in the
// lifecycle — sees the same wiring. The lifecycle half is validated by
// sandbox.Deps.Validate; this type adds the two command ports and validates them.
//
// # Why the command half is separate
//
// A lifecycle use case cannot reach Stream or Control (they are not in
// sandbox.Deps), and a command verb cannot reconfigure the runtime (the lifecycle
// fields are reachable, but this type has no verb that writes them). The split is
// by slice.
type Deps struct {
	// Sandbox is the lifecycle half: Runtime, Network, GuestAgent, Artifacts,
	// IDs, Machines, Sandboxes, Capacity, Locks, Logf.
	sandbox.Deps

	// Stream starts a command whose output is delivered incrementally. It is
	// separate from Control because the two have different contracts for the same
	// guest: Exec buffers to completion, Stream forwards as it arrives, and a
	// caller that needs the first cannot use the second.
	Stream ExecStreamer
	// Control is the guest control channel, BOTH halves, for the callers that
	// genuinely need the whole thing: the composition root hands one adapter to
	// the lifecycle use cases and to these command verbs.
	//
	// It is a SECOND NAME for the same value as the embedded GuestAgent, not a
	// second wiring. The embed serves the lifecycle slots (WaitReady, Provision,
	// Resume, Sync); this field serves Exec. Go resolves a promoted embed and a
	// direct field with the same name in favour of the direct one, so the two
	// cannot be confused at a call site — but they MUST be the same adapter, and
	// validate states that rather than trusting the wiring to remember.
	Control GuestAgent
	// ProcessSignaller is the explicit-kill channel. It is OPTIONAL here because
	// only the kill verb consumes it: a wiring that never serves kill (the fake
	// backend, or a test of Exec/RunCommand) must not fail validation for it.
	// NewKillCommand requires it and panics without it.
	ProcessSignaller ProcessSignaller
}

// Validate rejects a half-wired Deps at construction time rather than at the
// first command.
//
// The lifecycle half is validated by sandbox.Deps.Validate, which owns the rule
// for its fields; this function validates what this package added and then runs
// that, so a nil Stream is reported the same way a nil Runtime is.
func (d Deps) Validate() error {
	missing := ""
	switch {
	case d.Stream == nil:
		missing = "Stream"
	}
	if missing != "" {
		return fmt.Errorf("%w: %s is nil", ErrMisconfigured, missing)
	}
	// The guest control channel is validated HERE, not by sandbox.Deps.Validate,
	// and not twice: the command verbs need its Exec half, so a wiring that
	// accepted it as optional would reach Control.Exec with a nil agent. The
	// lifecycle half's GuestAgent is the SAME adapter by contract, so one check
	// per interface covers both.
	if d.Control == nil {
		return fmt.Errorf("%w: Control is nil", ErrMisconfigured)
	}
	return d.Deps.Validate()
}
