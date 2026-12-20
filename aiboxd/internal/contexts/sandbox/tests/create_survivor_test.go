package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// A create that fails while its VMM survives must leave a RECORD behind.
//
// The handle is deliberately kept so the process can be stopped, but a handle
// nothing can name is only reachable by the restart sweep. Worse, the id is free
// again: a retry create with the same name reuses the same jail directory and
// truncates the serial log and the disks of a process that is still writing them.
// So the Failed aggregate is stored, a duplicate create is refused, and a stop can
// clean the survivor.

func createFailingWithSurvivingVMM(t *testing.T) *support {
	t.Helper()
	h := newSupport()
	h.runtime.FailStop(errors.New("vmm refused to die"))
	h.agent.FailReady(errors.New("guest never answered"))
	return h
}

// TestCreateWithASurvivingVMMRecordsTheSandbox: the Failed aggregate is in the
// repo, so its id is taken and its handle is reachable from a request.
func TestCreateWithASurvivingVMMRecordsTheSandbox(t *testing.T) {
	cmd := validCreateCommand()
	cmd.ID = "survivor"
	h := createFailingWithSurvivingVMM(t)

	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("sandbox.CreateSandbox = %v, want sandbox.ErrProcessSurvived", err)
	}
	if sb == nil || sb.State() != sandbox.StateFailed {
		t.Fatalf("sandbox = %+v, want a Failed aggregate", sb)
	}

	stored, err := h.repo.Get("survivor")
	if err != nil {
		t.Fatalf("the Failed sandbox was not recorded: %v; nothing can stop its VMM by id", err)
	}
	if stored != sb {
		t.Fatal("the stored aggregate is not the Failed one the create returned")
	}
	if _, err := h.deps().Machines.Get(sb.MachineRef()); err != nil {
		t.Fatalf("the surviving handle is not resident: %v", err)
	}
}

// TestCreateRetryOverASurvivingVMMIsRefused: the second create must not boot into
// the same jail directory. It is 409 sandbox_exists, and no second boot happens.
func TestCreateRetryOverASurvivingVMMIsRefused(t *testing.T) {
	cmd := validCreateCommand()
	cmd.ID = "survivor"
	h := createFailingWithSurvivingVMM(t)

	if _, err := h.creater().CreateSandbox(context.Background(), cmd); !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("first create = %v, want sandbox.ErrProcessSurvived", err)
	}
	boots := len(h.runtime.Specs())
	h.rec.Reset()

	if _, err := h.creater().CreateSandbox(context.Background(), cmd); !errors.Is(err, sandbox.ErrSandboxExists) {
		t.Fatalf("retry create = %v, want sandbox.ErrSandboxExists", err)
	}
	if got := len(h.runtime.Specs()); got != boots {
		t.Fatalf("the refused create booted: %d boots, want %d", got, boots)
	}
}

// TestStopCleansASurvivorLeftByACreate: the record exists so stop can reach the
// process. The stop succeeds once the VMM can be killed.
func TestStopCleansASurvivorLeftByACreate(t *testing.T) {
	cmd := validCreateCommand()
	cmd.ID = "survivor"
	h := createFailingWithSurvivingVMM(t)

	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("create = %v, want sandbox.ErrProcessSurvived", err)
	}
	repo := h.repo
	h.runtime.FailStop(nil) // the VM can now be killed
	before := len(h.runtime.Stops())

	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox on the create's survivor = %v", err)
	}
	if got := len(h.runtime.Stops()); got == before {
		t.Fatal("Runtime.Stop was not called: the surviving VMM was never reached")
	}
	if _, err := h.deps().Machines.Get(sb.MachineRef()); !errors.Is(err, sandbox.ErrMachineNotFound) {
		t.Fatalf("the handle survived a successful stop: %v", err)
	}
}

// TestCreateWithASurvivingVMMKeepsTheDisk: a live VMM may still be writing it, so
// the record must not come at the price of a Discard.
func TestCreateWithASurvivingVMMKeepsTheDisk(t *testing.T) {
	cmd := validCreateCommand()
	cmd.ID = "survivor"
	h := createFailingWithSurvivingVMM(t)

	if _, err := h.creater().CreateSandbox(context.Background(), cmd); !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("create = %v", err)
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v): the disk of a live VMM was removed", got)
	}
}
