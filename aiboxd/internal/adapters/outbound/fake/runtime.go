package fake

import (
	"aiboxd/internal/domain/sandbox"
	"context"
	"fmt"
)

// Machine is an in-memory booted-VM handle. It implements sandbox.Machine,
// including the channel and attachment facts that interface carries, so app
// tests exercise the real interface shape the kata adapter will use.
type Machine struct {
	ref     sandbox.MachineRef
	console []string
	spec    sandbox.BootSpec
}

func (m *Machine) Ref() sandbox.MachineRef { return m.ref }

func (m *Machine) ConsoleLogs() []string {
	out := make([]string, len(m.console))
	copy(out, m.console)
	return out
}

// Spec returns the BootSpec the machine was created from.
func (m *Machine) Spec() sandbox.BootSpec { return m.spec }

// VsockPath is the host-side UDS the fake's guest agent would listen on. It is
// derived from the sandbox id rather than from a real socket, since nothing
// exists to bind; its only job is to be non-empty and stable per VM.
func (m *Machine) VsockPath() string {
	return "/run/aiboxd/" + m.spec.SandboxID + "/kata.sock"
}

// GuestNetwork is the attachment the guest was booted with, which is exactly
// the value Boot received — never a re-derivation, so the FC config and the
// UpdateInterface payload cannot disagree.
func (m *Machine) GuestNetwork() sandbox.Attachment { return m.spec.Network }

// Runtime fakes a VMM.
type Runtime struct {
	Rec     *Recorder
	nextPID sandbox.MachineRef

	bootErr error
	stopErr error

	specs  []sandbox.BootSpec
	refs   []sandbox.MachineRef
	booted map[sandbox.MachineRef]*Machine
	// published is the host writable path each Stop would have copied the jail
	// copy back onto, in order. See Stop.
	published []string
}

// NewRuntime returns a Runtime that hands out pids starting at 4000 and never
// fails. Use the fields to inject failures.
func NewRuntime(rec *Recorder) *Runtime {
	return &Runtime{Rec: rec, nextPID: 4000, booted: map[sandbox.MachineRef]*Machine{}}
}

// FailBoot makes every subsequent Boot return err.
func (r *Runtime) FailBoot(err error) { r.bootErr = err }

// FailStop makes every subsequent Stop return err.
func (r *Runtime) FailStop(err error) { r.stopErr = err }

func (r *Runtime) Boot(_ context.Context, spec sandbox.BootSpec) (sandbox.Machine, error) {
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
func (r *Runtime) Stop(_ context.Context, m sandbox.Machine) error {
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
	// The real adapter publishes the guest's writes from the jail copy back onto
	// the host writable before it removes the tree (see the firecracker process
	// package). The fake has no jail tree and no files, so it records the path it
	// WOULD have published instead of pretending to write one: a fake that
	// invented file content would let an app test assert a disk no real run
	// produced.
	//
	// The port hands Stop a sandbox.Machine, which carries no spec, so the path is
	// read from the fake's own handle. A machine this fake did not boot has no
	// writable to publish, and the type assertion above already refused it.
	published := ""
	if fm, ok := m.(*Machine); ok {
		published = fm.Spec().WritablePath
	}
	r.published = append(r.published, published)
	return nil
}

// Published returns, in Stop order, the host writable paths a real Stop would
// have published the guest's writes onto.
func (r *Runtime) Published() []string {
	out := make([]string, len(r.published))
	copy(out, r.published)
	return out
}

// Specs returns the BootSpecs seen, in order.
func (r *Runtime) Specs() []sandbox.BootSpec {
	out := make([]sandbox.BootSpec, len(r.specs))
	copy(out, r.specs)
	return out
}

// Stops returns the refs passed to Stop, in order.
func (r *Runtime) Stops() []sandbox.MachineRef {
	out := make([]sandbox.MachineRef, len(r.refs))
	copy(out, r.refs)
	return out
}

var _ sandbox.Runtime = (*Runtime)(nil)
