package model

import "fmt"

// MinMemoryMiB is the smallest guest memory the proven demo booted.
//
// Measured, not estimated, and the measurement is the citation:
// `demo/jailer-net/run.sh --mem 256` was run twice on this host. Both runs'
// guest consoles contained `Reached target kata-containers.target`, and the
// second run reported `PASS: guest reached kata-containers.target after 3s`.
// 2 GiB was the prior working value used while a different defect was being
// chased, and 512 MiB failed once in an earlier session.
//
// It is a FLOOR on one guest's memory, and that is all it is: it does not set a
// density ceiling. Density is decided by whichever of four host bounds runs out
// first — available RAM, RLIMIT_NOFILE, the neighbour table, and the operator's
// -max-sandboxes — and this constant enters only the first of them, as the
// per-guest divisor when the flag was not used to pick a different -mem. A
// daemon holds no sandboxes at all without -max-sandboxes, so this floor cannot
// be what caps them. It must only move on a new measurement.
const MinMemoryMiB = 256

// MemoryMiB is guest memory in mebibytes. Only NewMemoryMiB can produce a
// valid value; the zero value is deliberately invalid so a forgotten
// constructor is rejected rather than silently booting a 0 MiB guest.
type MemoryMiB int

func NewMemoryMiB(mib int) (MemoryMiB, error) {
	if mib <= 0 {
		return 0, fmt.Errorf("%w: %d MiB is not a positive integer", ErrInvalidMemory, mib)
	}
	if mib < MinMemoryMiB {
		return 0, fmt.Errorf("%w: %d MiB is below the minimum of %d MiB", ErrInvalidMemory, mib, MinMemoryMiB)
	}
	return MemoryMiB(mib), nil
}

// Valid reports whether m came from NewMemoryMiB.
func (m MemoryMiB) Valid() bool { return m >= MinMemoryMiB }

func (m MemoryMiB) String() string { return fmt.Sprintf("%dMiB", int(m)) }

// Resources is the validated resource envelope carried to guest provisioning:
// the guest's memory and vCPU count plus an optional container pids limit
// (zero uses the adapter's default). It reuses MemoryMiB and VCPUs so the same
// floors and sentinels guard every path.
type Resources struct {
	MemoryMiB MemoryMiB
	VCPUs     VCPUs
	PidsLimit int64
}

// NewResources validates a memory/vcpu pair and returns the envelope.
func NewResources(memoryMiB, vcpus int) (Resources, error) {
	mem, err := NewMemoryMiB(memoryMiB)
	if err != nil {
		return Resources{}, err
	}
	cpu, err := NewVCPUs(vcpus)
	if err != nil {
		return Resources{}, err
	}
	return Resources{MemoryMiB: mem, VCPUs: cpu}, nil
}

// Validate reports whether every field in r is usable.
func (r Resources) Validate() error {
	if !r.MemoryMiB.Valid() {
		return fmt.Errorf("%w: memory %v is invalid", ErrInvalidMemory, r.MemoryMiB)
	}
	if !r.VCPUs.Valid() {
		return fmt.Errorf("%w: %d vcpus is invalid", ErrInvalidVCPUs, r.VCPUs)
	}
	if r.PidsLimit < 0 {
		return fmt.Errorf("%w: pids limit %d is negative", ErrInvalidResources, r.PidsLimit)
	}
	return nil
}

// Valid reports whether r passes Validate.
func (r Resources) Valid() bool { return r.Validate() == nil }

// VCPUs is a guest vCPU count. Only NewVCPUs can produce a valid value.
type VCPUs int

func NewVCPUs(n int) (VCPUs, error) {
	if n < 1 {
		return 0, fmt.Errorf("%w: %d is below the minimum of 1", ErrInvalidVCPUs, n)
	}
	return VCPUs(n), nil
}

// Valid reports whether v came from NewVCPUs.
func (v VCPUs) Valid() bool { return v >= 1 }

func (v VCPUs) String() string { return fmt.Sprintf("%dvcpu", int(v)) }
