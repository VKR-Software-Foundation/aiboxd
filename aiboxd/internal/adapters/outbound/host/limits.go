// Package host is an outbound adapter slice:
// it answers the host prerequisite questions from syscalls and /proc.
// It may depend only on the standard library and its own subpackages; the rule is enforced by internal/adapters/outbound/host/tests/imports_test.go.
// The package answers four questions about the machine aiboxd runs on, and
// nothing else: how many descriptors this process may hold, how much memory is
// actually available, how large the kernel's neighbour table is, and whether the
// configured cache directory can reflink.
//
// # Advisory, except the prerequisites
//
// The descriptor limit must be able to hold the configured sandboxes, and the cache
// directory's filesystem must support reflink, or the daemon would come up and then
// fail at the moment a guest is needed. Everything else — memory, the neighbour
// table — is advisory, because a number read from /proc is a snapshot of a
// workload-dependent quantity and refusing startup on one would block a host that
// works.
//
// # Nothing here changes the host
//
// No function in this package writes a sysctl. The neighbour table is READ and the
// remedy is RETURNED as text for an operator to apply; a daemon that silently raised
// gc_thresh would be changing a host-wide kernel parameter on behalf of a program
// that does not own the host. The only write is the reflink probe's temporary files
// in the cache directory, which are removed on every path.
package host

import "fmt"

// Required is the descriptor budget capacity sandboxes need: capacity * perVM.
//
// A capacity of 0 means no limit was configured, so there is nothing to size
// against and the requirement is 0. That is why an uncapped daemon never fails the
// fd prerequisite — and why Required is total rather than returning an error.
func Required(capacity, perVM uint64) uint64 {
	return capacity * perVM
}

// Constraint is which of the three bounds runs out first for a given host.
type Constraint int

const (
	// ConstraintUnknown is "not computable": a factor needed for the comparison was
	// not read, so no claim is made. It is deliberately distinct from a computed
	// capacity of 0, which would mean "nothing fits".
	ConstraintUnknown Constraint = iota
	// ConstraintMemory is host memory.
	ConstraintMemory
	// ConstraintNoFile is the descriptor limit.
	ConstraintNoFile
	// ConstraintARP is the kernel's neighbour table.
	ConstraintARP
)

func (c Constraint) String() string {
	switch c {
	case ConstraintMemory:
		return "memory"
	case ConstraintNoFile:
		return "file descriptors"
	case ConstraintARP:
		return "neighbour table"
	case ConstraintUnknown:
		return "unknown"
	}
	return fmt.Sprintf("Constraint(%d)", int(c))
}

// BindingInput is the three per-host factors and the per-sandbox memory cost the
// binding computation needs. Zero per-VM values mean "not known", not "free".
//
// The descriptor and neighbour costs are NOT here: they are this package's own
// constants (EstimatedARPEntriesPerSandbox and the fd budget the caller passes
// separately), so a caller states only what it actually measured.
type BindingInput struct {
	MemoryMiBAvailable uint64
	MemoryMiBPerVM     uint64
	NoFileHard         uint64
	NoFilePerVM        uint64
	ARPEntries         uint64
	// ARPEntriesPerVM overrides EstimatedARPEntriesPerSandbox when non-zero. A test
	// that wants a specific ratio sets it; production leaves it 0 and gets the
	// package estimate.
	ARPEntriesPerVM uint64
}

// Binding is the answer: which constraint allows the fewest sandboxes, and that
// number.
type Binding struct {
	Constraint Constraint
	Capacity   uint64
}

// Binds reports which constraint runs out first, and the capacity it allows.
//
// THE ANSWER IS THE MINIMUM, not the first constraint that is present: a host with
// plenty of RAM and a small descriptor limit is fd-bound, and an implementation that
// reported RAM whenever RAM was readable would name the wrong remedy. A factor that
// was not read (a zero per-VM cost, or no memory figure at all) makes the whole
// answer ConstraintUnknown rather than a guess at the remaining two.
func Binds(in BindingInput) Binding {
	if in.MemoryMiBAvailable == 0 || in.MemoryMiBPerVM == 0 || in.NoFilePerVM == 0 || in.ARPEntries == 0 {
		return Binding{Constraint: ConstraintUnknown}
	}
	arpPerVM := in.ARPEntriesPerVM
	if arpPerVM == 0 {
		arpPerVM = EstimatedARPEntriesPerSandbox
	}
	byMemory := Binding{Constraint: ConstraintMemory, Capacity: in.MemoryMiBAvailable / in.MemoryMiBPerVM}
	byNoFile := Binding{Constraint: ConstraintNoFile, Capacity: in.NoFileHard / in.NoFilePerVM}
	byARP := Binding{Constraint: ConstraintARP, Capacity: in.ARPEntries / arpPerVM}

	out := byMemory
	if byNoFile.Capacity < out.Capacity {
		out = byNoFile
	}
	if byARP.Capacity < out.Capacity {
		out = byARP
	}
	return out
}
