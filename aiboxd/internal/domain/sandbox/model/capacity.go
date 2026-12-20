package model

import "fmt"

// MaxSandboxes is the operator's ADMISSION limit: how many sandboxes this process
// will hold at once. Only NewMaxSandboxes can produce a valid value.
//
// # Why this is an admission number and not a derived one
//
// It is the limit an operator STATES (-max-sandboxes). A capacity derived from
// host RAM or descriptors would be a guess about what the caller will ask for: a
// localhost client legitimately requests -memory 4096 on a host that could hold
// sixteen 256 MiB guests, so any start-time arithmetic gives the wrong answer for
// a request that is perfectly legal. The derived numbers still have a use — they
// are reported as advisories, and the descriptor ones are a startup prerequisite
// (internal/adapters/outbound/host) — but they never decide admission.
//
// # Zero is unconfigured, not zero capacity
//
// Zero means no limit was asked for: it is LEGAL, and it admits everything. A
// reading of zero as "capacity zero" would refuse every create on a box that set
// no flag at all, which is the opposite of inert. The zero VALUE of the type is
// the same request, so a Deps assembled without a capacity is uncapped.
type MaxSandboxes int

// NewMaxSandboxes validates n and returns the limit.
//
// A negative n is refused rather than clamped: it is a typo, and the one plausible
// typo (-1 for "unlimited", from a reader who learned that convention elsewhere)
// would otherwise become a refusal of everything. Unconfigured is spelled 0.
func NewMaxSandboxes(n int) (MaxSandboxes, error) {
	if n < 0 {
		return 0, fmt.Errorf("%w: %d is negative; use 0 for no limit", ErrInvalidCapacity, n)
	}
	return MaxSandboxes(n), nil
}

// Configured reports whether an operator actually asked for a limit.
//
// It is what keeps "the box did not configure this" distinguishable from "the box
// configured 0", which the status report and every advisory must not conflate.
func (m MaxSandboxes) Configured() bool { return m > 0 }

// Admits reports whether one more sandbox may be created while current are live.
//
// The boundary is the whole contract: with a limit of n, the sandbox that would be
// the (n+1)th is refused, so current == n is full and current == n-1 is not.
// An unconfigured limit admits unconditionally.
func (m MaxSandboxes) Admits(current int) bool {
	if !m.Configured() {
		return true
	}
	return current < int(m)
}

// String is the report's rendering: the number, or the literal word for an
// unconfigured limit. It never renders an unconfigured limit as a number, because
// a reader cannot tell a real capacity from a placeholder once it is one.
func (m MaxSandboxes) String() string {
	if !m.Configured() {
		return "unconfigured"
	}
	return fmt.Sprint(int(m))
}
