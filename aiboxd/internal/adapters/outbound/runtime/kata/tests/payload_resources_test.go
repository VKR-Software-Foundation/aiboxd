package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/shared/image"
)

// The guest payload carries cgroup resource limits by default (derived from the
// sandbox memory/cpu defaults) and honours an explicit ResourceLimits override.
// Invalid limits are refused before any spec reaches the guest.

func TestSpecDefaultResourceLimitsAreOn(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}}, payload.SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if spec.Linux == nil || spec.Linux.Resources == nil {
		t.Fatal("Linux.Resources is nil; the default payload must carry cgroup resource limits")
	}
	res := spec.Linux.Resources
	if res.Memory == nil {
		t.Fatal("Linux.Resources.Memory is nil")
	}
	wantMemory := int64(model.MinMemoryMiB) * 1024 * 1024
	if got := res.Memory.Limit; got != wantMemory {
		t.Errorf("Memory.Limit = %d, want %d (the %d MiB sandbox floor)", got, wantMemory, model.MinMemoryMiB)
	}
	if res.CPU == nil {
		t.Fatal("Linux.Resources.CPU is nil")
	}
	if got := res.CPU.Quota; got != payload.DefaultCPUPeriodMicros {
		t.Errorf("CPU.Quota = %d, want %d (1 vCPU)", got, payload.DefaultCPUPeriodMicros)
	}
	if got := res.CPU.Period; got != uint64(payload.DefaultCPUPeriodMicros) {
		t.Errorf("CPU.Period = %d, want %d", got, payload.DefaultCPUPeriodMicros)
	}
	if res.Pids == nil {
		t.Fatal("Linux.Resources.Pids is nil")
	}
	if got := res.Pids.Limit; got != payload.DefaultPidsLimit {
		t.Errorf("Pids.Limit = %d, want %d", got, payload.DefaultPidsLimit)
	}
}

func TestResourceLimitsExplicitOverride(t *testing.T) {
	limits := &payload.ResourceLimits{
		MemoryBytes:     512 * 1024 * 1024,
		SwapBytes:       768 * 1024 * 1024,
		CPUQuotaMicros:  50000,
		CPUPeriodMicros: 100000,
		CPUShares:       512,
		PidsLimit:       64,
	}
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{Resources: limits})
	if err != nil {
		t.Fatalf("containerSpec with explicit limits = %v", err)
	}
	res := spec.Linux.Resources
	if res.Memory.Limit != limits.MemoryBytes {
		t.Errorf("Memory.Limit = %d, want %d", res.Memory.Limit, limits.MemoryBytes)
	}
	if res.Memory.Swap != limits.SwapBytes {
		t.Errorf("Memory.Swap = %d, want %d", res.Memory.Swap, limits.SwapBytes)
	}
	if res.CPU.Quota != limits.CPUQuotaMicros {
		t.Errorf("CPU.Quota = %d, want %d", res.CPU.Quota, limits.CPUQuotaMicros)
	}
	if res.CPU.Period != uint64(limits.CPUPeriodMicros) {
		t.Errorf("CPU.Period = %d, want %d", res.CPU.Period, limits.CPUPeriodMicros)
	}
	if res.CPU.Shares != limits.CPUShares {
		t.Errorf("CPU.Shares = %d, want %d", res.CPU.Shares, limits.CPUShares)
	}
	if res.Pids.Limit != limits.PidsLimit {
		t.Errorf("Pids.Limit = %d, want %d", res.Pids.Limit, limits.PidsLimit)
	}
}

func TestResourceLimitsSharesOnlyOverrideAndDefaultPids(t *testing.T) {
	limits := &payload.ResourceLimits{
		MemoryBytes: 300 * 1024 * 1024,
		CPUShares:   256,
	}
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{Resources: limits})
	if err != nil {
		t.Fatalf("containerSpec with shares-only limits = %v", err)
	}
	res := spec.Linux.Resources
	if res.CPU.Shares != 256 {
		t.Errorf("CPU.Shares = %d, want 256", res.CPU.Shares)
	}
	if res.CPU.Quota != 0 || res.CPU.Period != 0 {
		t.Errorf("CPU quota/period = %d/%d, want 0/0 when shares are selected", res.CPU.Quota, res.CPU.Period)
	}
	if res.Pids.Limit != payload.DefaultPidsLimit {
		t.Errorf("Pids.Limit = %d, want the default %d when zero", res.Pids.Limit, payload.DefaultPidsLimit)
	}
}

func TestResourceLimitsRejectsInvalid(t *testing.T) {
	goodMemory := int64(512 * 1024 * 1024)
	tests := []struct {
		name   string
		limits *payload.ResourceLimits
		want   string
	}{
		{
			name:   "memory_zero",
			limits: &payload.ResourceLimits{},
			want:   "memory",
		},
		{
			name:   "memory_negative",
			limits: &payload.ResourceLimits{MemoryBytes: -1},
			want:   "memory",
		},
		{
			name:   "swap_negative",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, SwapBytes: -1},
			want:   "swap",
		},
		{
			name:   "swap_below_memory",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, SwapBytes: goodMemory - 1},
			want:   "swap",
		},
		{
			name:   "quota_negative",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, CPUQuotaMicros: -1},
			want:   "quota",
		},
		{
			name:   "period_negative",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, CPUPeriodMicros: -1},
			want:   "period",
		},
		{
			name:   "period_without_quota",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, CPUPeriodMicros: 100000},
			want:   "period",
		},
		{
			name: "period_too_small",
			limits: &payload.ResourceLimits{
				MemoryBytes: goodMemory, CPUQuotaMicros: 1000, CPUPeriodMicros: payload.MinCPUPeriodMicros - 1,
			},
			want: "period",
		},
		{
			name: "period_too_large",
			limits: &payload.ResourceLimits{
				MemoryBytes: goodMemory, CPUQuotaMicros: 1000, CPUPeriodMicros: payload.MaxCPUPeriodMicros + 1,
			},
			want: "period",
		},
		{
			name:   "shares_too_small",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, CPUShares: 1},
			want:   "shares",
		},
		{
			name:   "shares_too_large",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, CPUShares: payload.MaxCPUShares + 1},
			want:   "shares",
		},
		{
			name:   "pids_negative",
			limits: &payload.ResourceLimits{MemoryBytes: goodMemory, PidsLimit: -1},
			want:   "pids",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
				payload.SpecRequest{Resources: tt.limits})
			if err == nil {
				t.Fatalf("containerSpec accepted invalid resource limits %+v, built %+v", tt.limits, spec)
			}
			if spec != nil {
				t.Fatalf("containerSpec returned a spec alongside its error: %+v", spec)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestProvisionCarriesGuestResourcesIntoTheContainerSpec(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	spec := ports.GuestSpec{
		SandboxID:   "sb-res",
		Hostname:    "sb-res",
		Network:     testAttachment(),
		ImageConfig: image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		Resources:   &model.Resources{MemoryMiB: 512, VCPUs: 2},
		DNS:         []string{"203.0.113.9"},
	}
	if err := a.Provision(withAgentTimeout(t), m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	real := realContainerCreate(t, stub)
	oci := real.GetOCI()
	if oci.GetProcess() == nil {
		t.Fatal("real container has no Process")
	}
	if !oci.Process.GetNoNewPrivileges() {
		t.Error("Process.NoNewPrivileges = false; provisioning must default to hardened containers")
	}
	if oci.GetLinux().GetSeccomp() == nil {
		t.Error("Linux.Seccomp is nil; provisioning must default to a seccomp profile")
	}
	res := oci.GetLinux().GetResources()
	if res == nil || res.GetMemory() == nil {
		t.Fatal("Linux.Resources.Memory is nil; GuestSpec.Resources did not reach the container spec")
	}
	if got, want := res.Memory.GetLimit(), int64(512)*1024*1024; got != want {
		t.Errorf("Memory.Limit = %d, want %d from GuestSpec.Resources.MemoryMiB", got, want)
	}
	if got, want := res.GetCPU().GetQuota(), int64(2*payload.DefaultCPUPeriodMicros); got != want {
		t.Errorf("CPU.Quota = %d, want %d from GuestSpec.Resources.VCPUs", got, want)
	}
	if got := res.GetCPU().GetPeriod(); got != uint64(payload.DefaultCPUPeriodMicros) {
		t.Errorf("CPU.Period = %d, want %d", got, payload.DefaultCPUPeriodMicros)
	}
	if res.GetPids() == nil || res.GetPids().GetLimit() != payload.DefaultPidsLimit {
		t.Errorf("Pids.Limit = %v, want default %d", res.GetPids().GetLimit(), payload.DefaultPidsLimit)
	}
}

func TestProvisionDefaultsToHardenedContainerWhenGuestResourcesNil(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	if err := a.Provision(withAgentTimeout(t), m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	real := realContainerCreate(t, stub)
	oci := real.GetOCI()
	if !oci.GetProcess().GetNoNewPrivileges() {
		t.Error("default provisioned container Process.NoNewPrivileges = false")
	}
	if oci.GetLinux().GetSeccomp() == nil {
		t.Error("default provisioned container Linux.Seccomp is nil")
	}
	res := oci.GetLinux().GetResources()
	if res == nil || res.GetMemory() == nil || res.GetMemory().GetLimit() <= 0 {
		t.Fatal("default provisioned container carries no memory limit")
	}
	if res.GetPids() == nil || res.GetPids().GetLimit() <= 0 {
		t.Error("default provisioned container carries no pids limit")
	}
}
