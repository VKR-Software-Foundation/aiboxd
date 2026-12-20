package statuscmd

import (
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/host"
)

// This file renders the DENSITY rows of `aiboxd status`: sandboxes, capacity,
// nofile, memory and bindings.
//
// It is separate from the report model because each row is a small, independent
// judgement ("is this a measurement or an absence?"), and a row can be changed or
// tested without the table around it.

// sandboxesRow is how many sandboxes this report could count.
//
// An UNREAD count is said so and never shown as 0: "0 live" on a host with ten
// running guests is worse than "unavailable", because it looks like a measurement.
func (d densityReport) sandboxesRow() string {
	if d.live < 0 {
		return "unavailable (no repository)"
	}
	return fmt.Sprintf("%d live", d.live)
}

// capacityRow is the operator's -max-sandboxes.
//
// The unconfigured case is the literal word, and deliberately carries no digits: a
// derived figure would be indistinguishable from a configured one in the pasted
// report an operator files a bug with.
func (d densityReport) capacityRow() string {
	if !d.capacity.Configured() {
		return "unconfigured (uncapped; nothing is sized against the host)"
	}
	return fmt.Sprintf("%s (-max-sandboxes)", d.capacity.String())
}

// noFileRow is the descriptor limit, and — when a capacity is configured — the
// requirement it is compared against.
//
// Unconfigured means NO HEADROOM WAS COMPUTED, which is stated rather than implied:
// printing the limit alone next to a capacity row would invite the reader to
// conclude that some comparison had been made.
func (d densityReport) noFileRow() string {
	if !d.densityConfigured() {
		return "no headroom computed (capacity unconfigured)"
	}
	if d.host.noFileErr != nil {
		return fmt.Sprintf("unreadable (%v); no headroom computed", d.host.noFileErr)
	}
	required := host.Required(uint64(d.capacity), host.EstimatedFdsPerSandbox)
	verdict := "suffices"
	if d.host.noFile < required {
		// Not a fault: capacity never moves the exit code. The daemon's own
		// startup preflight is what refuses this, and it says so there.
		verdict = "SHORT — the daemon refused this at startup"
	}
	return fmt.Sprintf("hard %d, needs %d for %s at %d each: %s",
		d.host.noFile, required, d.capacity.String(), host.EstimatedFdsPerSandbox, verdict)
}

// memoryRow is MemAvailable, in MiB.
//
// MemAvailable and not MemFree: MemFree excludes reclaimable page cache and would
// understate what a guest can use by the whole cache.
func (d densityReport) memoryRow() string {
	if !d.densityConfigured() {
		return "not read (capacity unconfigured)"
	}
	if d.host.memMiBErr != nil {
		return fmt.Sprintf("unreadable (%v)", d.host.memMiBErr)
	}
	return fmt.Sprintf("%d MiB available (MemAvailable)", d.host.memMiB)
}

// bindingRow names which of the four bounds runs out first, and the capacity it
// allows — the answer to "what should I set -max-sandboxes to".
//
// It is derived from the SAME capacity the row above prints, and reports
// "unknown: capacity unconfigured" rather than a guess when there is nothing to
// derive from.
func (d densityReport) bindingRow() string {
	if !d.densityConfigured() {
		return "unknown: capacity unconfigured"
	}
	if in := d.densityInput(); in != nil {
		b := host.Binds(*in)
		if b.Constraint != host.ConstraintUnknown {
			return fmt.Sprintf("%s (allows %d at the current limits)", b.Constraint, b.Capacity)
		}
	}
	return "unknown: a factor this host reports could not be read"
}

// densityConfigured reports whether a capacity was set, which is what decides
// whether any of the derived rows computed anything at all.
func (d densityReport) densityConfigured() bool { return d.capacity.Configured() }

// densityInput assembles the comparison, or nil when a factor is missing.
//
// RAM's per-guest cost is the configured -mem, which is the only per-VM memory
// figure the daemon itself uses; the neighbour count is the package's labelled
// ESTIMATE, so the binding answer inherits that label in the README rather than
// claiming a measurement.
func (d densityReport) densityInput() *host.BindingInput {
	if d.host.noFileErr != nil || d.host.memMiBErr != nil || d.host.neighErr != nil {
		return nil
	}
	return &host.BindingInput{
		MemoryMiBAvailable: d.host.memMiB,
		MemoryMiBPerVM:     d.memMiBPerGuest,
		NoFileHard:         d.host.noFile,
		NoFilePerVM:        host.EstimatedFdsPerSandbox,
		ARPEntries:         d.host.neigh.Third,
	}
}

// joinErrors is every error on one line, semicolon-separated, or nil when there are
// none. It is what the exit rule's single `assets` field holds when several are
// missing.
func joinErrors(errs []error) error {
	if len(errs) == 0 {
		return nil
	}
	parts := make([]string, len(errs))
	for i, e := range errs {
		parts[i] = e.Error()
	}
	return errors.New(strings.Join(parts, "; "))
}
