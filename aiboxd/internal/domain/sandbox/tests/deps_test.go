package tests

import (
	"context"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// TestDepsRejectsAHalfWiredDeps is the wiring guard for the sandbox use cases'
// Deps: a sandbox.Deps missing one of its own ports must be refused by Validate() rather
// than panic on the first create with a nil dereference.
//
// fullyWiredDeps fills every field, so each case can clear exactly one and state
// which one is missing. The table is the contract: a port ADDED to sandbox.Deps but not to
// this table goes unvalidated, so a reader adding a field adds a row here.
func TestDepsRejectsAHalfWiredDeps(t *testing.T) {
	fields := map[string]func(*sandbox.Deps){
		"Runtime":    func(d *sandbox.Deps) { d.Runtime = nil },
		"Network":    func(d *sandbox.Deps) { d.Network = nil },
		"GuestAgent": func(d *sandbox.Deps) { d.GuestAgent = nil },
		"Artifacts":  func(d *sandbox.Deps) { d.Artifacts = nil },
		"IDs":        func(d *sandbox.Deps) { d.IDs = nil },
		"Machines":   func(d *sandbox.Deps) { d.Machines = nil },
		"Sandboxes":  func(d *sandbox.Deps) { d.Sandboxes = nil },
		"Locks":      func(d *sandbox.Deps) { d.Locks = nil },
	}

	for name, clear := range fields {
		t.Run(name, func(t *testing.T) {
			d := fullyWiredDeps()
			if err := d.Validate(); err != nil {
				t.Fatalf("fully wired sandbox.Deps.Validate() = %v, want nil", err)
			}
			clear(&d)
			if err := d.Validate(); err == nil {
				t.Fatalf("Deps with %s nil passed Validate(); it must be refused at wiring", name)
			}
		})
	}
}

// fullyWiredDeps is a sandbox.Deps with every port set, for the validation table above.
//
// The dependencies are stubs rather than the real adapters: this test proves the
// VALIDATION, and the package it lives in may not import an adapter anyway. A
// nil-valued concrete type would be a non-nil interface holding nil, which is a
// different bug those tests cannot see — see the nil-pointer note in usecase.go.
func fullyWiredDeps() sandbox.Deps {
	return sandbox.Deps{
		Runtime:    stubRuntime{},
		Network:    stubNetwork{},
		GuestAgent: stubAgent{},
		Artifacts:  stubArtifacts{},
		IDs:        stubIDs{},
		Machines:   sandbox.NewMachines(),
		Sandboxes:  stubRepo{},
		Locks:      sandbox.NewLocks(),
	}
}

type stubRuntime struct{}

func (stubRuntime) Boot(_ context.Context, spec sandbox.BootSpec) (sandbox.Machine, error) {
	return nil, nil
}
func (stubRuntime) Stop(_ context.Context, m sandbox.Machine) error { return nil }

type stubNetwork struct{}

func (stubNetwork) Attach(_ context.Context, sandboxID string) (sandbox.Attachment, error) {
	return sandbox.Attachment{}, nil
}
func (stubNetwork) Carrier(_ context.Context, att sandbox.Attachment) error { return nil }
func (stubNetwork) Egress(_ context.Context, att sandbox.Attachment) (sandbox.Attachment, error) {
	return att, nil
}
func (stubNetwork) Detach(_ context.Context, att sandbox.Attachment) error { return nil }

type stubAgent struct{}

func (stubAgent) WaitReady(_ context.Context, m sandbox.Machine) error { return nil }
func (stubAgent) Provision(_ context.Context, m sandbox.Machine, spec sandbox.GuestSpec) error {
	return nil
}
func (stubAgent) Resume(_ context.Context, m sandbox.Machine, spec sandbox.GuestSpec) error {
	return nil
}
func (stubAgent) Sync(_ context.Context, m sandbox.Machine) error { return nil }

type stubArtifacts struct{}

func (stubArtifacts) Materialize(_ context.Context, ref image.ImageRef) (sandbox.Artifact, error) {
	return sandbox.Artifact{}, nil
}
func (stubArtifacts) Writable(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	return art, nil
}
func (stubArtifacts) Preserve(_ context.Context, sandboxID string) (int64, error) { return 0, nil }
func (stubArtifacts) Reopen(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	return art, nil
}
func (stubArtifacts) ClonePreserved(_ context.Context, art sandbox.Artifact, sourceSandboxID, destSandboxID string) (sandbox.Artifact, error) {
	return art, nil
}
func (stubArtifacts) DiscardWritable(_ context.Context, sandboxID string) error { return nil }
func (stubArtifacts) SweepTransient(_ context.Context, liveSandboxes, liveSnapshots []string) (int, error) {
	return 0, nil
}
func (stubArtifacts) Discard(_ context.Context, sandboxID string) error   { return nil }
func (stubArtifacts) Purge(_ context.Context, sandboxID string) error     { return nil }
func (stubArtifacts) Release(_ context.Context, ref image.ImageRef) error { return nil }

type stubIDs struct{}

func (stubIDs) NewID() string         { return "sb-1" }
func (stubIDs) NewSnapshotID() string { return "snap-1" }

type stubRepo struct{}

func (stubRepo) Live() int { return 0 }
func (stubRepo) Get(id string) (*sandbox.Sandbox, error) {
	return nil, sandbox.ErrSandboxNotFound
}
func (stubRepo) Put(sb *sandbox.Sandbox) {}
func (stubRepo) Delete(id string) error  { return sandbox.ErrSandboxNotFound }
func (stubRepo) IDs() []string           { return nil }
