package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// The resource envelope a create/resume command carries must reach the guest
// provisioning spec, because the container payload derives its cgroup limits
// from it. The zero command memory/vcpus use the same defaults the aggregate
// itself uses.

func TestCreateCarriesResourcesToGuestSpec(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.MemoryMiB = 512
	cmd.VCPUs = 2

	if _, err := h.creater().CreateSandbox(context.Background(), cmd); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}
	specs := h.agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("provision specs = %d, want 1", len(specs))
	}
	res := specs[0].Resources
	if res == nil {
		t.Fatal("spec.Resources = nil; the command's memory/vcpus did not reach the guest")
	}
	if res.MemoryMiB != sandbox.MemoryMiB(512) {
		t.Errorf("spec.Resources.MemoryMiB = %v, want 512MiB", res.MemoryMiB)
	}
	if res.VCPUs != sandbox.VCPUs(2) {
		t.Errorf("spec.Resources.VCPUs = %v, want 2vcpu", res.VCPUs)
	}
}

func TestCreateDefaultsResourcesIntoGuestSpec(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.MemoryMiB = 0
	cmd.VCPUs = 0

	if _, err := h.creater().CreateSandbox(context.Background(), cmd); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}
	specs := h.agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("provision specs = %d, want 1", len(specs))
	}
	res := specs[0].Resources
	if res == nil {
		t.Fatal("spec.Resources = nil; the defaults did not reach the guest")
	}
	if res.MemoryMiB != sandbox.MemoryMiB(sandbox.MinMemoryMiB) {
		t.Errorf("spec.Resources.MemoryMiB = %v, want the %dMiB floor", res.MemoryMiB, sandbox.MinMemoryMiB)
	}
	if res.VCPUs != sandbox.VCPUs(1) {
		t.Errorf("spec.Resources.VCPUs = %v, want 1vcpu", res.VCPUs)
	}
}

func TestResumeCarriesResourcesToGuestSpec(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.ID = "sb-res"
	cmd.MemoryMiB = 512
	cmd.VCPUs = 2
	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}
	repo := repoWith(sb)
	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if _, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb)); err != nil {
		t.Fatalf("sandbox.ResumeSandbox: %v", err)
	}
	specs := h.agent.ResumeSpecs()
	if len(specs) != 1 {
		t.Fatalf("resume specs = %d, want 1", len(specs))
	}
	res := specs[0].Resources
	if res == nil {
		t.Fatal("resume spec.Resources = nil; the fresh guest lost the sandbox's resources")
	}
	if res.MemoryMiB != sandbox.MemoryMiB(512) || res.VCPUs != sandbox.VCPUs(2) {
		t.Errorf("resume spec.Resources = %+v, want 512MiB/2vcpu", *res)
	}
}

func TestResourcesValidate(t *testing.T) {
	if _, err := sandbox.NewResources(512, 2); err != nil {
		t.Fatalf("NewResources(512, 2) = %v", err)
	}
	if _, err := sandbox.NewResources(sandbox.MinMemoryMiB-1, 1); !errors.Is(err, sandbox.ErrInvalidMemory) {
		t.Errorf("NewResources below memory floor err = %v, want ErrInvalidMemory", err)
	}
	if _, err := sandbox.NewResources(512, 0); !errors.Is(err, sandbox.ErrInvalidVCPUs) {
		t.Errorf("NewResources with zero vcpus err = %v, want ErrInvalidVCPUs", err)
	}
	res := sandbox.Resources{MemoryMiB: 512, VCPUs: 1, PidsLimit: -1}
	if err := res.Validate(); !errors.Is(err, sandbox.ErrInvalidResources) {
		t.Errorf("negative pids Validate err = %v, want ErrInvalidResources", err)
	}
}
