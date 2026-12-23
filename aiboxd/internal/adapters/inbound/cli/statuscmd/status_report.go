package statuscmd

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"fmt"
	"io"
	"strings"

	"aiboxd/internal/adapters/outbound/host"
	"aiboxd/internal/domain/sandbox"
)

// This file is `aiboxd status`'s REPORT: the row model behind the table, the
// per-row probes of capacity, nofile, memory and bindings, and the printer.
//
// It is separate from status.go (the command) and status_probe.go (the lock,
// listener and netns probes) because the report is the one part an operator reads:
// every row is a fact collected from somewhere else, and having them together is
// what makes "did anything change meaning" a one-file question.

// statusReport is what `status` found, collected before anything is printed so the
// process's health can be decided from the values rather than from a print.
type statusReport struct {
	opts *options.Options
	root options.RootConfig
	out  io.Writer
	// quiet suppresses the report; the exit code carries the answer alone.
	quiet bool
	// verbose restores the long-form detail the default output keeps terse.
	verbose  bool
	lock     LockProbeResult
	listener listenerState
	assets   error
	// assetProblems is every missing asset, in startup order; `assets` is their
	// joined message. Both exist so the one-line report and the exit rule read
	// the same collection.
	assetProblems []error
	netNS         dirState
	// tokenSource is which rung of the chain would supply the credential, and
	// tokenFile is the file's state. Neither holds the value: a status report is
	// pasted into bug reports (tokenfile.go, TokenFileState).
	tokenSource options.TokenSource
	tokenFile   options.TokenFileState
	// density is the capacity/host block, collected so the five rows read the same
	// values and so nothing about it reaches the exit rule: capacity is a REPORT,
	// and healthy() below is deliberately blind to it.
	density densityReport
}

// densityReport is the capacity-and-host block of the report.
//
// It exists as a value rather than as five independent lookups because the rows
// are read together and must not disagree: `binding` is computed from the same
// capacity `capacity` prints, and a second read of the flag is how a report ends
// up saying "8" while naming a constraint derived from "0".
type densityReport struct {
	// capacity is the operator's -max-sandboxes after domain validation. Its zero
	// value is UNCAPPED, printed as the terse fact 0 (uncapped) rather than as a
	// derived number: a guess cannot be told from a configured value once the
	// report is pasted into a bug report.
	capacity sandbox.MaxSandboxes
	// live is the count of sandboxes the daemon reported, or -1 when the count
	// could not be read. liveReason names why it was unavailable so the report
	// can distinguish a dead daemon from an unreadable token and a client error.
	live       int
	liveReason string
	// host is what could be read about the machine. A field that was not read is
	// reported as unread, never as zero.
	host densityHost
	// memMiBPerGuest is the configured -mem, the per-guest figure the binding row
	// divides available memory by. It is the daemon's own number, not a guess.
	memMiBPerGuest uint64
}

// densityHost is the host facts the density rows print.
type densityHost struct {
	noFile    uint64
	noFileErr error
	memMiB    uint64
	memMiBErr error
	neigh     host.Thresholds
	neighErr  error
	probed    bool
}

// collectDensity reads the host and the configured capacity for the report.
//
// It reads NOTHING when no capacity is configured: with no limit there is no
// requirement to compare against, so the rows must say "no headroom computed"
// rather than print a comparison against a number nobody set. This is also what
// keeps `status` fast and free of /proc reads on the default configuration.
func (r *statusReport) collectDensity() {
	capacity, err := r.opts.CapacityOf()
	if err != nil {
		// validate() has already refused an invalid value, so this is unreachable;
		// an unconfigured capacity is the honest rendering if it ever is not.
		capacity = 0
	}
	r.density.capacity = capacity
	r.density.live, r.density.liveReason = r.countSandboxes()
	r.density.memMiBPerGuest = uint64(r.opts.MemMiB())
	if !capacity.Configured() {
		return
	}
	h := host.System()
	r.density.host.probed = true
	r.density.host.noFile, r.density.host.noFileErr = h.NoFileHard()
	r.density.host.memMiB, r.density.host.memMiBErr = h.MemAvailableMiB()
	r.density.host.neigh, r.density.host.neighErr = h.NeighbourThresholds()
}

// statusLabels are the report's first column, one per check. They are constants
// so the status column cannot drift by a space per call site.
var statusLabels = map[string]string{
	"lock":       "Lock",
	"config":     "Config",
	"backend":    "Backend",
	"assets-dir": "Asset Dir",
	"listener":   "Listener",
	"netns-dir":  "Netns Dir",
	"assets":     "Assets",
	"token":      "Token",
	// The density block. These five are the bounds an operator must reconcile
	// before a capacity number means anything, so they are rows of the same
	// report rather than a paragraph in a wiki.
	"sandboxes": "Sandboxes",
	"capacity":  "Capacity",
	"nofile":    "Nofile",
	"memory":    "Memory",
	"binding":   "Binding",
}

// statusRow is one report line: a label, its value, and whether it is a
// sub-detail indented one level deeper than the row above it.
type statusRow struct {
	label string
	value string
	sub   bool
}

// statusColumns lays the report out as one aligned `Key: value` row per check.
// Facts, not verdicts.
func statusColumns(rows []statusRow) []string {
	width := 0
	for _, r := range rows {
		indent := 1
		if r.sub {
			indent = 2
		}
		if n := indent + len(r.label); n > width {
			width = n
		}
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		indent := " "
		if r.sub {
			indent = "  "
		}
		prefix := indent + r.label
		out[i] = prefix + ":" + strings.Repeat(" ", width-len(prefix)+2) + r.value
	}
	return out
}

// healthy is the exit code's rule, and it is deliberately about EXPECTATIONS
// rather than "everything is up":
//
//   - assets must be present whenever -backend=real (a broken configuration is a
//     fault whatever else is true);
//   - a listener that was REQUESTED must accept;
//   - a lock must be held when the configuration is one that RUNS A DAEMON —
//     -backend=real, or any -http. `-backend=fake` with no -http is the CLI demo:
//     no socket, nothing to own, so "no lock" is the normal state and not a fault.
//
// The alternative — "always require a lock" — would make `status` unusable for
// the exact configuration `make conformance` starts, and a readiness probe that
// fails on a healthy host teaches the operator to ignore it.
func (r *statusReport) healthy() bool {
	if r.assets != nil {
		return false
	}
	if r.opts.HTTPAddr() != "" && r.listener.state != listenerOpen {
		return false
	}
	// A daemon is EXPECTED when it is the real backend, or when any listener was
	// asked for. A stale lock file in either case is a fault: something once ran
	// here and did not clean up, which is exactly what an operator needs to know.
	if r.daemonExpected() {
		if r.lock.State != lockHeld {
			return false
		}
	}
	return true
}

// daemonExpected reports whether this configuration implies a running daemon.
func (r *statusReport) daemonExpected() bool {
	return r.opts.Backend() == options.BackendReal || r.opts.HTTPAddr() != ""
}

// print is the report: one aligned `Key: value` row per check under a Server:
// section header, in the order the exit rule reads them. A missing asset is its
// own row, so the count of rows is the count of problems rather than a sentence
// about them.
func (r *statusReport) print() {
	config := r.root.ConfigPath()
	if config == "" {
		config = "(none)"
	}
	rows := []statusRow{
		{label: statusLabels["backend"], value: r.opts.Backend()},
		{label: statusLabels["listener"], value: r.listener.describe(r.opts.HTTPAddr(), r.verbose)},
		{label: statusLabels["config"], value: config},
		{label: statusLabels["lock"], value: r.lock.Description},
		{label: statusLabels["netns-dir"], value: r.netNS.describe(r.opts.NetNSDir())},
		{label: statusLabels["token"], value: r.tokenFile.Row(r.tokenSource)},
		// The density block. It follows the daemon's own facts and precedes the
		// asset detail: it answers "how many can this host hold", the question
		// the rows above only establish the conditions for.
		{label: statusLabels["sandboxes"], value: r.density.sandboxesRow()},
		{label: statusLabels["capacity"], value: r.density.capacityRow(r.verbose)},
	}
	if r.density.densityConfigured() || r.verbose {
		// The derived rows are sub-detail of Capacity: printed only when a
		// capacity exists to derive them from (or when --verbose asks for the
		// long form), so an unconfigured report states the absence once.
		rows = append(rows,
			statusRow{label: statusLabels["nofile"], value: r.density.noFileRow(), sub: true},
			statusRow{label: statusLabels["memory"], value: r.density.memoryRow(), sub: true},
			statusRow{label: statusLabels["binding"], value: r.density.bindingRow(), sub: true},
		)
	}
	if root := r.opts.AssetsRootForReport(); root != "" {
		// The row names the directory the four resolved paths actually share, NOT
		// the value of -assets-dir. The two differ whenever an operator names the
		// paths individually, which is the ordinary deployment: -assets-dir then
		// stays at its default and describes nothing. Reporting the setting
		// instead of the system is how this line once read "/usr/share/aiboxd/assets"
		// while the daemon served a tree under /var/lib.
		rows = append(rows, statusRow{label: statusLabels["assets-dir"], value: root})
	}
	if len(r.assetProblems) == 0 {
		rows = append(rows, statusRow{label: statusLabels["assets"], value: assetsLine(r.opts)})
	} else {
		for _, p := range r.assetProblems {
			rows = append(rows, statusRow{label: statusLabels["assets"], value: p.Error()})
		}
	}
	fmt.Fprintln(r.out, "Server:")
	for _, line := range statusColumns(rows) {
		fmt.Fprintln(r.out, line)
	}
}

// assetsLine is the asset verdict when there is nothing to complain about: the
// healthy case, or a backend that needs no assets at all. The failing case is one
// row per missing asset (statusReport.print), so this function never has an error
// to render.
func assetsLine(opts *options.Options) string {
	if opts.Backend() != options.BackendReal {
		return "not checked (backend " + opts.Backend() + " needs none)"
	}
	return "ok"
}
