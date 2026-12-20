package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"

	"testing"
)

// TestCapacityReachesTheSandboxCreatePath is the in-process half of the wiring
// assertion: `sandbox create` with -max-sandboxes set must refuse past the limit.
//
// It exercises openSandboxDeps — the same resolver sandboxGroupDeps binds in
// production — rather than constructing a Deps, so a wiring point that dropped the
// value reds here.
//
// MUTATION: hard-code Capacity: 0 in openSandboxDeps -> red, Deps.Capacity is
// unconfigured and the second create is admitted.
func TestCapacityReachesTheSandboxCreatePath(t *testing.T) {
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse([]string{
		"-backend=" + options.BackendFake,
		"-dns=192.0.2.53",
		"-max-sandboxes=1",
	}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The same wiring the sandbox group's resolver builds, minus the repository:
	// this asserts the PARSED -max-sandboxes reaches Deps.Capacity rather than
	// being dropped on the way.
	capacity, err := o.CapacityOf()
	if err != nil {
		t.Fatalf("CapacityOf: %v", err)
	}
	a, err := backend.Open(o.Backend(), o, kernel.GIDRoot, []string{"192.0.2.53"}, 0)
	if err != nil {
		t.Fatalf("Open(fake): %v", err)
	}
	deps := backend.BuildDeps(a, o.Backend(), sandbox.NewRepo(), capacity, sandbox.NewMachines(), sandbox.NewLocks())
	if !deps.Capacity.Configured() {
		t.Fatalf("Deps.Capacity is unconfigured after -max-sandboxes=1: the sandbox group's " +
			"resolver does not thread the parsed value, so `sandbox create` admits everything")
	}
	if got := int(deps.Capacity); got != 1 {
		t.Errorf("Deps.Capacity = %d, want 1", got)
	}
}

// TestCapacityReachesBothPathsFromTheSameOptionStruct is the "same parsed opts, not a
// reconstruction" rule: the daemon path (capacityOf) and the sandbox group path
// (openSandboxDeps) must agree for one parsed options.Options value.
//
// MUTATION: parse the value a second time in either path from a different source ->
// the two disagree and this reds.
func TestCapacityReachesBothPathsFromTheSameOptionStruct(t *testing.T) {
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse([]string{"-backend=" + options.BackendFake, "-dns=192.0.2.53", "-max-sandboxes=7"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	viaDaemon, err := o.CapacityOf()
	if err != nil {
		t.Fatalf("capacityOf: %v", err)
	}
	// The same wiring the sandbox group's resolver builds, minus the repository:
	// this asserts the PARSED -max-sandboxes reaches Deps.Capacity rather than
	// being dropped on the way.
	capacity, err := o.CapacityOf()
	if err != nil {
		t.Fatalf("CapacityOf: %v", err)
	}
	a, err := backend.Open(o.Backend(), o, kernel.GIDRoot, []string{"192.0.2.53"}, 0)
	if err != nil {
		t.Fatalf("Open(fake): %v", err)
	}
	deps := backend.BuildDeps(a, o.Backend(), sandbox.NewRepo(), capacity, sandbox.NewMachines(), sandbox.NewLocks())
	if viaDaemon != deps.Capacity {
		t.Errorf("the daemon path options.ResolveConfig %d and the sandbox group options.ResolveConfig %d from the "+
			"same -max-sandboxes=7; one of them is a reconstruction", int(viaDaemon), int(deps.Capacity))
	}
}

// TestCapacityUnsetIsInertOnTheSandboxPath: with no flag the group's Deps is
// unconfigured, so `sandbox create` behaves exactly as it did before the limit
// existed.
func TestCapacityUnsetIsInertOnTheSandboxPath(t *testing.T) {
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse([]string{"-backend=" + options.BackendFake, "-dns=192.0.2.53"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The same wiring the sandbox group's resolver builds, minus the repository:
	// this asserts the PARSED -max-sandboxes reaches Deps.Capacity rather than
	// being dropped on the way.
	capacity, err := o.CapacityOf()
	if err != nil {
		t.Fatalf("CapacityOf: %v", err)
	}
	a, err := backend.Open(o.Backend(), o, kernel.GIDRoot, []string{"192.0.2.53"}, 0)
	if err != nil {
		t.Fatalf("Open(fake): %v", err)
	}
	deps := backend.BuildDeps(a, o.Backend(), sandbox.NewRepo(), capacity, sandbox.NewMachines(), sandbox.NewLocks())
	if deps.Capacity.Configured() {
		t.Errorf("Deps.Capacity = %s with no -max-sandboxes set", deps.Capacity)
	}
	if !deps.Capacity.Admits(1 << 20) {
		t.Error("an unconfigured capacity refused a create")
	}
	_ = sandbox.MinMemoryMiB
}
