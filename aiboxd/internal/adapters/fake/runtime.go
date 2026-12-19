package fake

import (
	"context"
	"fmt"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// Machine is an in-memory booted-VM handle. It implements ports.Machine,
// including the channel and attachment facts that interface carries, so app
// tests exercise the real interface shape the kata adapter will use.
type Machine struct {
	ref     domain.MachineRef
	console []string
	spec    ports.BootSpec
}

func (m *Machine) Ref() domain.MachineRef { return m.ref }

func (m *Machine) ConsoleLogs() []string {
	out := make([]string, len(m.console))
	copy(out, m.console)
	return out
}

// Spec returns the BootSpec the machine was created from.
func (m *Machine) Spec() ports.BootSpec { return m.spec }

// VsockPath is the host-side UDS the fake's guest agent would listen on. It is
// derived from the sandbox id rather than from a real socket, since nothing
// exists to bind; its only job is to be non-empty and stable per VM.
func (m *Machine) VsockPath() string {
	return "/run/aiboxd/" + m.spec.SandboxID + "/kata.sock"
}

// GuestNetwork is the attachment the guest was booted with, which is exactly
// the value Boot received — never a re-derivation, so the FC config and the
// UpdateInterface payload cannot disagree.
func (m *Machine) GuestNetwork() domain.Attachment { return m.spec.Network }

// Runtime fakes a VMM.
type Runtime struct {
	Rec     *Recorder
	nextPID domain.MachineRef

	bootErr error
	stopErr error

	specs  []ports.BootSpec
	refs   []domain.MachineRef
	booted map[domain.MachineRef]*Machine
}

// NewRuntime returns a Runtime that hands out pids starting at 4000 and never
// fails. Use the fields to inject failures.
func NewRuntime(rec *Recorder) *Runtime {
	return &Runtime{Rec: rec, nextPID: 4000, booted: map[domain.MachineRef]*Machine{}}
}

// FailBoot makes every subsequent Boot return err.
func (r *Runtime) FailBoot(err error) { r.bootErr = err }

// FailStop makes every subsequent Stop return err.
func (r *Runtime) FailStop(err error) { r.stopErr = err }

func (r *Runtime) Boot(_ context.Context, spec ports.BootSpec) (ports.Machine, error) {
	r.Rec.Record("runtime.Boot")
	r.specs = append(r.specs, spec)
	if r.bootErr != nil {
		return nil, r.bootErr
	}
	// The fake deliberately reports a pid from its own accounting, mirroring
	// the rule that a jailed VMM's pid comes from the jailer's pid file and
	// not from a scan of the process table (README constraint 1).
	pid := r.nextPID
	r.nextPID++
	console := append([]string(nil), spec.ConsoleLogPaths...)
	m := &Machine{ref: pid, console: console, spec: spec}
	r.booted[pid] = m
	return m, nil
}

// Stop records the ref of the machine it was handed.
//
// The port passes the whole handle (so a real runtime can tear down the
// directory it staged); the fake needs only the ref to decide whether it booted
// that machine, so it keeps recording refs and Stops() stays a []MachineRef for
// the app and HTTP tests that count teardowns.
func (r *Runtime) Stop(_ context.Context, m ports.Machine) error {
	r.Rec.Record("runtime.Stop")
	if m == nil {
		return fmt.Errorf("fake runtime: nil machine")
	}
	ref := m.Ref()
	r.refs = append(r.refs, ref)
	if r.stopErr != nil {
		return r.stopErr
	}
	if _, ok := r.booted[ref]; !ok {
		return fmt.Errorf("fake runtime: no machine with ref %d", ref)
	}
	return nil
}

// Specs returns the BootSpecs seen, in order.
func (r *Runtime) Specs() []ports.BootSpec {
	out := make([]ports.BootSpec, len(r.specs))
	copy(out, r.specs)
	return out
}

// Stops returns the refs passed to Stop, in order.
func (r *Runtime) Stops() []domain.MachineRef {
	out := make([]domain.MachineRef, len(r.refs))
	copy(out, r.refs)
	return out
}

var _ ports.Runtime = (*Runtime)(nil)
