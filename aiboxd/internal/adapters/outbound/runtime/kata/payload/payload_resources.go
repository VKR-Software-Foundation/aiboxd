package payload

import (
	"fmt"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/sandbox/model"
)

// Resource limit defaults and bounds. The default memory comes from the
// measured sandbox floor (model.MinMemoryMiB) and the default CPU from one
// vCPU, so a payload built without an explicit policy still carries limits
// derived from the same defaults the sandbox itself uses.
const (
	DefaultCPUPeriodMicros = 100000
	MinCPUPeriodMicros     = 1000
	MaxCPUPeriodMicros     = 1000000
	DefaultPidsLimit       = 1024
	MinCPUShares           = 2
	MaxCPUShares           = 262144
)

// ResourceLimits is the explicit cgroup resource policy for a container spec.
//
// A nil *ResourceLimits is the default hardened policy: MemoryBytes is the
// sandbox memory floor, CPU quota/period is one vCPU (100000/100000 micros) and
// PidsLimit is 1024. A non-nil policy is validated and overrides those fields:
// MemoryBytes must be positive, SwapBytes (when set) is the TOTAL memory+swap
// limit and must be at least MemoryBytes, CPU quota/period or shares must be
// sane, and PidsLimit must be non-negative (zero uses the default 1024).
type ResourceLimits struct {
	// MemoryBytes is the hard memory limit in bytes. Required and positive in
	// an explicit policy.
	MemoryBytes int64
	// SwapBytes is the total memory+swap limit in bytes, matching OCI's
	// LinuxMemory.Swap. Zero leaves swap unbounded by this field; when set it
	// must be at least MemoryBytes.
	SwapBytes int64
	// CPUQuotaMicros is the CFS quota in microseconds. Zero with zero
	// CPUPeriodMicros and zero CPUShares uses the default one-vCPU quota.
	CPUQuotaMicros int64
	// CPUPeriodMicros is the CFS period in microseconds. Zero defaults to
	// DefaultCPUPeriodMicros when CPUQuotaMicros is set.
	CPUPeriodMicros int64
	// CPUShares is the relative CPU weight (2..262144). Zero means unset.
	CPUShares uint64
	// PidsLimit is the maximum number of processes/tasks. Zero uses the
	// default DefaultPidsLimit; negative is invalid.
	PidsLimit int64
}

func defaultResourceLimits() *ResourceLimits {
	return &ResourceLimits{
		MemoryBytes:     int64(model.MinMemoryMiB) * 1024 * 1024,
		CPUQuotaMicros:  DefaultCPUPeriodMicros,
		CPUPeriodMicros: DefaultCPUPeriodMicros,
		PidsLimit:       DefaultPidsLimit,
	}
}

// resourcesToOCI validates a policy (nil = default hardened limits) and
// converts it to the OCI LinuxResources message kata-agent applies through its
// cgroup fs manager.
func resourcesToOCI(limits *ResourceLimits) (*agentgrpc.LinuxResources, error) {
	if limits == nil {
		limits = defaultResourceLimits()
	}
	if limits.MemoryBytes <= 0 {
		return nil, fmt.Errorf("resource limits: memory must be positive, got %d bytes", limits.MemoryBytes)
	}
	if limits.SwapBytes < 0 {
		return nil, fmt.Errorf("resource limits: swap must be non-negative, got %d bytes", limits.SwapBytes)
	}
	if limits.SwapBytes > 0 && limits.SwapBytes < limits.MemoryBytes {
		return nil, fmt.Errorf("resource limits: swap %d bytes is below the memory limit %d bytes; "+
			"OCI Swap is memory+swap", limits.SwapBytes, limits.MemoryBytes)
	}
	if limits.CPUQuotaMicros < 0 {
		return nil, fmt.Errorf("resource limits: cpu quota must be non-negative, got %d micros", limits.CPUQuotaMicros)
	}
	if limits.CPUPeriodMicros < 0 {
		return nil, fmt.Errorf("resource limits: cpu period must be non-negative, got %d micros", limits.CPUPeriodMicros)
	}
	if limits.CPUPeriodMicros > 0 && limits.CPUQuotaMicros == 0 {
		return nil, fmt.Errorf("resource limits: cpu period %d set without a cpu quota", limits.CPUPeriodMicros)
	}
	if limits.CPUShares != 0 && (limits.CPUShares < MinCPUShares || limits.CPUShares > MaxCPUShares) {
		return nil, fmt.Errorf("resource limits: cpu shares %d out of range %d..%d",
			limits.CPUShares, MinCPUShares, MaxCPUShares)
	}
	if limits.PidsLimit < 0 {
		return nil, fmt.Errorf("resource limits: pids limit must be non-negative, got %d", limits.PidsLimit)
	}

	period := limits.CPUPeriodMicros
	if limits.CPUQuotaMicros > 0 && period == 0 {
		period = DefaultCPUPeriodMicros
	}
	if period > 0 && (period < MinCPUPeriodMicros || period > MaxCPUPeriodMicros) {
		return nil, fmt.Errorf("resource limits: cpu period %d micros out of range %d..%d",
			period, MinCPUPeriodMicros, MaxCPUPeriodMicros)
	}

	memory := &agentgrpc.LinuxMemory{Limit: limits.MemoryBytes}
	if limits.SwapBytes > 0 {
		memory.Swap = limits.SwapBytes
	}
	cpu := &agentgrpc.LinuxCPU{Shares: limits.CPUShares}
	switch {
	case limits.CPUQuotaMicros > 0:
		cpu.Quota = limits.CPUQuotaMicros
		cpu.Period = uint64(period)
	case limits.CPUShares == 0:
		cpu.Quota = DefaultCPUPeriodMicros
		cpu.Period = uint64(DefaultCPUPeriodMicros)
	}
	pidsLimit := limits.PidsLimit
	if pidsLimit == 0 {
		pidsLimit = DefaultPidsLimit
	}
	return &agentgrpc.LinuxResources{
		Memory: memory,
		CPU:    cpu,
		Pids:   &agentgrpc.LinuxPids{Limit: pidsLimit},
	}, nil
}
