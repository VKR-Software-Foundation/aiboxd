package statuscmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/client"
	"aiboxd/internal/adapters/outbound/host"
)

// This file renders the DENSITY rows of `aiboxd status`: sandboxes, capacity,
// nofile, memory and bindings.
//
// It is separate from the report model because each row is a small, independent
// judgement ("is this a measurement or an absence?"), and a row can be changed or
// tested without the table around it.

// sandboxesRow is how many sandboxes the daemon reported.
//
// An UNREAD count is said so and never shown as 0: "0" on a host with ten
// running guests is worse than "unavailable", because it looks like a measurement.
func (d densityReport) sandboxesRow() string {
	if d.live < 0 {
		if d.liveReason == "" {
			return "unavailable"
		}
		return "unavailable (" + d.liveReason + ")"
	}
	return fmt.Sprintf("%d", d.live)
}

// capacityRow is the operator's -max-sandboxes.
//
// The unconfigured case is a short fact, not a sentence: 0 (uncapped). The
// long-form explanation is behind --verbose.
func (d densityReport) capacityRow(verbose bool) string {
	if !d.capacity.Configured() {
		if verbose {
			return "unconfigured (uncapped; nothing is sized against the host)"
		}
		return "0 (uncapped)"
	}
	return d.capacity.String()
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

// countSandboxes asks the daemon for its sandbox list, but only when the
// listener answered AND a credential is available. The two refusals are
// distinct facts: a dead daemon is not an unreadable token.
func (r *statusReport) countSandboxes() (int, string) {
	if r.listener.state != listenerOpen {
		return -1, "daemon not running"
	}
	token, ok := r.sandboxToken()
	if !ok {
		return -1, "token not readable"
	}
	c := client.New(r.opts.HTTPAddr(), token, client.Options{Timeout: 2 * time.Second})
	sandboxes, err := c.List(context.Background())
	if err != nil {
		return -1, shortClientError(err)
	}
	return len(sandboxes), ""
}

// sandboxToken resolves the credential the same way the daemon verbs do: a
// supplied source first, then the token file. It never generates one.
func (r *statusReport) sandboxToken() (string, bool) {
	if src, tok := r.opts.SelectedToken(); src != options.TokenNone {
		if tok = strings.TrimSpace(tok); tok != "" {
			return tok, true
		}
	}
	if r.tokenSource != options.TokenFile {
		return "", false
	}
	b, err := os.ReadFile(r.opts.TokenPath())
	if err != nil {
		return "", false
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", false
	}
	return tok, true
}

// shortClientError reduces a client failure to a short reason for the sandboxes
// row, without leaking a URL or a wrapped transport sentence.
func shortClientError(err error) string {
	var apiErr *client.Error
	if errors.As(err, &apiErr) {
		if apiErr.Code != "" {
			return apiErr.Code
		}
		return "daemon rejected the request"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		switch {
		case errors.Is(urlErr.Err, syscall.ECONNREFUSED):
			return "connection refused"
		case errors.Is(urlErr.Err, context.DeadlineExceeded):
			return "timed out"
		}
		return "connection failed"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	return "request failed"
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
