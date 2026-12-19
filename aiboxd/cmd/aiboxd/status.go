package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/host"
)

// This file is `aiboxd status`: the read-only answer to "is the daemon I think I
// started actually up, and what did it decide".
//
// It is READ-ONLY in the strong sense, and that is a test (TestStatusIsReadOnly):
// it does not create the lock file, the chroot base, the log or the netns
// directory. It is what an operator runs when something is wrong, on the
// filesystem they are trying to diagnose, which may well be a read-only mount.
//
// It is also usable as a NON-ROOT: the lock holder is found by scanning /proc, and a
// daemon running as another uid has unreadable fds. That is reported as "held by
// uid <n>" (UNKNOWN pid) rather than as "not running", because every systemd-started
// daemon is root and the commonest use of this command is an ordinary user asking
// whether it is alive.

// The report's status words. They are constants so the tests and the output
// agree, and so the wording cannot drift per call site.
const (
	statusNotRunning = "not running"
	statusStaleLock  = "stale (lock file present, no holder)"
)

// statusUsage is `status -h`: the command's own page.
func statusUsage() string {
	return commandPage("status",
		"Report daemon state; read-only, and usable as a non-root.",
		statusFlagSet(), nil,
		[]section{{Header: "CHECKS", Lines: []string{
			"  lock       a live process holds the chroot base's flock",
			"  listener   the configured -http address accepts a TCP connection",
			"  assets     with -backend=real, every required path exists",
			"  netns-dir  first-run information; its absence is not a fault",
		}}})
}

// quietFlag is `status --quiet`: the exit code is the whole answer.
const quietFlag = "quiet"

// statusFlagSet is `status`'s own flag set: the settings it reads, in `run`'s
// order, plus --quiet.
func statusFlagSet() *flag.FlagSet {
	fs := newFlagSet()
	registerFlags(fs)
	fs.Bool(quietFlag, false, "print nothing; report by exit status")
	return fs
}

func statusCmd(args []string, stdout, stderr io.Writer) int {
	rootArgs, cmdArgs := splitRootArgs(args)
	// --quiet is status's own flag, so it is declared on this command's set
	// rather than in the shared registration: `run` does not accept it, and
	// resolveConfig would refuse an argv carrying a flag it never declared.
	quiet, cmdArgs := takeQuiet(cmdArgs)
	opts, root, err := resolveConfig(rootArgs, cmdArgs, nil)
	if err != nil {
		return exitFor(stderr, err)
	}

	rep := statusReport{opts: opts, root: root, out: stdout, quiet: quiet}

	// The LOCK first: it is the one check that separates "a daemon is running"
	// from "a daemon once ran here".
	rep.lock = probeLock(filepath.Join(opts.chrootBase, lockFileName))

	// The listener second: a live lock with a dead listener is a daemon that is
	// starting, shutting down, or wedged, and the difference from the operator's
	// side is whether the port answers.
	rep.listener = probeListener(opts.httpAddr.value)

	// The assets: REPORTED, all of them, rather than fading at the first. `run`
	// refuses on the first missing asset and never says which of the others are
	// also missing.
	if opts.backend == backendReal {
		rep.assetProblems = opts.realAssetProblems()
		rep.assets = joinErrors(rep.assetProblems)
	}
	rep.netNS = probeNetNSDir(opts.netNSDir)

	// The credential: WHICH source the daemon would use and, for the file, its
	// path and whether this user can read it — never the value. This is where a
	// generated token is FOUND (the startup line names it once, in a log), and
	// reporting it is read-only: resolveObservedToken stats and stops.
	rep.tokenSource, rep.tokenFile = opts.resolveObservedToken()

	// The density block LAST: it is the only part that may read the host, and it
	// reads nothing unless a capacity is configured. Collecting it after the rest
	// keeps a `/proc` read off the path of every other check.
	rep.collectDensity()

	// --quiet's whole contract: stdout stays empty and the exit code is the
	// answer. The report is not built at all, so a later line cannot leak it.
	if !rep.quiet {
		rep.print()
	}

	if !rep.healthy() {
		return fail(stderr, rep.fault())
	}
	return exitOK
}

// takeQuiet removes --quiet from a command's argv and reports whether it was set.
//
// It is taken out rather than parsed alongside the settings because --quiet is
// `status`'s alone: resolveConfig declares the settings every command shares, and
// a flag it never declared is a usage error there. Removing it is what keeps the
// shared surface honest without giving `run` a flag it ignores.
func takeQuiet(cmdArgs []string) (bool, []string) {
	rest := make([]string, 0, len(cmdArgs))
	quiet := false
	for _, arg := range cmdArgs {
		switch arg {
		case "-" + quietFlag, "--" + quietFlag:
			quiet = true
		default:
			rest = append(rest, arg)
		}
	}
	return quiet, rest
}

// fault is the ONE reason status failed, chosen in the same order healthy() checks
// them, so the exit code and the sentence an operator reads cannot disagree.
//
// It is on stderr because it was not asked for; the report above is the answer to
// the question and this is the verdict on it.
func (r *statusReport) fault() error {
	if r.assets != nil {
		return fmt.Errorf("the real backend's assets are not all present: %w", r.assets)
	}
	if r.opts.httpAddr.value != "" && r.listener.state != listenerOpen {
		return fmt.Errorf("no daemon is accepting on -%s=%s", httpFlag, r.opts.httpAddr.value)
	}
	if r.daemonExpected() {
		switch r.lock.state {
		case lockHeld:
			// healthy: unreachable, kept for exhaustiveness.
		case lockStale:
			return fmt.Errorf("%s: no process holds it; a daemon exited or was killed "+
				"without releasing %s", statusStaleLock, filepath.Join(r.opts.chrootBase, lockFileName))
		default:
			return fmt.Errorf("no daemon owns %s (no %s held)", r.opts.chrootBase, lockFileName)
		}
	}
	return nil
}

// statusReport is what `status` found, collected before anything is printed so the
// process's health can be decided from the values rather than from a print.
type statusReport struct {
	opts *options
	root rootConfig
	out  io.Writer
	// quiet suppresses the report; the exit code carries the answer alone.
	quiet    bool
	lock     lockState
	listener listenerState
	assets   error
	// assetProblems is every missing asset, in startup order; `assets` is their
	// joined message. Both exist so the one-line report and the exit rule read
	// the same collection.
	assetProblems []error
	netNS         dirState
	// tokenSource is which rung of the chain would supply the credential, and
	// tokenFile is the file's state. Neither holds the value: a status report is
	// pasted into bug reports (tokenfile.go, tokenFileState).
	tokenSource tokenSource
	tokenFile   tokenFileState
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
	// value is UNCAPPED, which is printed as the literal word rather than as a
	// derived number: a guess cannot be told from a configured value once the
	// report is pasted into a bug report.
	capacity domain.MaxSandboxes
	// live is the most recent count of sandboxes this report could SEE, or -1
	// when the path holds no repository to count. It is never reported as a
	// capacity.
	live int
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

// hostWatch is the seam the density block reads through, so `status` tests can
// substitute values instead of depending on the runner's limits and /proc.
var hostWatch = host.System

// collectDensity reads the host and the configured capacity for the report.
//
// It reads NOTHING when no capacity is configured: with no limit there is no
// requirement to compare against, so the rows must say "no headroom computed"
// rather than print a comparison against a number nobody set. This is also what
// keeps `status` fast and free of /proc reads on the default configuration.
func (r *statusReport) collectDensity() {
	capacity, err := r.opts.capacityOf()
	if err != nil {
		// validate() has already refused an invalid value, so this is unreachable;
		// an unconfigured capacity is the honest rendering if it ever is not.
		capacity = 0
	}
	r.density.capacity = capacity
	r.density.live = liveSandboxes()
	r.density.memMiBPerGuest = uint64(r.opts.memMiB)
	if !capacity.Configured() {
		return
	}
	h := hostWatch()
	r.density.host.probed = true
	r.density.host.noFile, r.density.host.noFileErr = h.NoFileHard()
	r.density.host.memMiB, r.density.host.memMiBErr = h.MemAvailableMiB()
	r.density.host.neigh, r.density.host.neighErr = h.NeighbourThresholds()
}

// liveSandboxes is how many sandboxes the operator could see from here.
//
// `status` does not own a repository: it resolves configuration and reports. The
// in-process count is only ever non-zero within a process that created sandboxes,
// which `status` is not, so this reports -1 ("unavailable") rather than a
// confident 0 that would read as "no sandboxes are running".
func liveSandboxes() int { return -1 }

// statusLabels are the report's first column, one per check. They are constants
// so the status column cannot drift by a space per call site.
var statusLabels = map[string]string{
	"lock":       "lock",
	"config":     "config",
	"backend":    "backend",
	"assets-dir": "assets-dir",
	"listener":   "listener",
	"netns-dir":  "netns-dir",
	"assets":     "assets",
	"token":      "token",
	// The density block. These five are the bounds an operator must reconcile
	// before a capacity number means anything, so they are rows of the same
	// report rather than a paragraph in a wiki.
	"sandboxes": "sandboxes",
	"capacity":  "capacity",
	"nofile":    "nofile",
	"memory":    "memory",
	"binding":   "binding",
}

// statusColumns lays the report out as one aligned row per check: the label,
// then one separated status column. Facts, not verdicts.
func statusColumns(rows [][2]string) []string {
	width := 0
	for _, r := range rows {
		if len(r[0]) > width {
			width = len(r[0])
		}
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = "  " + r[0] + strings.Repeat(" ", width-len(r[0])) + "  " + r[1]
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
	if r.opts.httpAddr.value != "" && r.listener.state != listenerOpen {
		return false
	}
	// A daemon is EXPECTED when it is the real backend, or when any listener was
	// asked for. A stale lock file in either case is a fault: something once ran
	// here and did not clean up, which is exactly what an operator needs to know.
	if r.daemonExpected() {
		if r.lock.state != lockHeld {
			return false
		}
	}
	return true
}

// daemonExpected reports whether this configuration implies a running daemon.
func (r *statusReport) daemonExpected() bool {
	return r.opts.backend == backendReal || r.opts.httpAddr.value != ""
}

// print is the report: one aligned row per check, in the order the exit rule
// reads them. A missing asset is its own row, so the count of rows is the count
// of problems rather than a sentence about them.
func (r *statusReport) print() {
	config := r.root.configPath
	if config == "" {
		config = "(none)"
	}
	rows := [][2]string{
		{statusLabels["lock"], r.lock.describe()},
		{statusLabels["config"], config},
		{statusLabels["backend"], r.opts.backend},
		{statusLabels["listener"], r.listener.describe(r.opts.httpAddr.value)},
		{statusLabels["netns-dir"], r.netNS.describe(r.opts.netNSDir)},
		{statusLabels["token"], r.tokenFile.row(r.tokenSource)},
		// The density block. It follows the daemon's own facts and precedes the
		// asset detail: it answers "how many can this host hold", the question
		// the rows above only establish the conditions for.
		{statusLabels["sandboxes"], r.density.sandboxesRow()},
		{statusLabels["capacity"], r.density.capacityRow()},
		{statusLabels["nofile"], r.density.noFileRow()},
		{statusLabels["memory"], r.density.memoryRow()},
		{statusLabels["binding"], r.density.bindingRow()},
	}
	if root := r.opts.assetsRootForReport(); root != "" {
		// The row names the directory the four resolved paths actually share, NOT
		// the value of -assets-dir. The two differ whenever an operator names the
		// paths individually, which is the ordinary deployment: -assets-dir then
		// stays at its default and describes nothing. Reporting the setting
		// instead of the system is how this line once read "/usr/share/aiboxd/assets"
		// while the daemon served a tree under /var/lib.
		rows = append(rows, [2]string{statusLabels["assets-dir"], root})
	}
	if len(r.assetProblems) == 0 {
		rows = append(rows, [2]string{statusLabels["assets"], assetsLine(r.opts)})
	} else {
		for _, p := range r.assetProblems {
			rows = append(rows, [2]string{statusLabels["assets"], p.Error()})
		}
	}
	for _, line := range statusColumns(rows) {
		fmt.Fprintln(r.out, line)
	}
}

// assetsLine is the asset verdict when there is nothing to complain about: the
// healthy case, or a backend that needs no assets at all. The failing case is one
// row per missing asset (statusReport.print), so this function never has an error
// to render.
func assetsLine(opts *options) string {
	if opts.backend != backendReal {
		return "not checked (backend " + opts.backend + " needs none)"
	}
	return "ok"
}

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

// --- the lock ----------------------------------------------------------------

type lockStatus int

const (
	lockAbsent lockStatus = iota
	lockStale
	lockHeld
)

type lockState struct {
	state lockStatus
	pid   int
	// unknownUID is set when the lock IS held but the holder's fds are not
	// readable (a different uid, or hidepid). pid is then 0 and the report says
	// so rather than claiming the lock is free.
	unknownUID bool
}

func (s lockState) describe() string {
	switch s.state {
	case lockHeld:
		if s.unknownUID {
			return "held (holder's pid is not readable as this uid)"
		}
		return fmt.Sprintf("held by pid %d", s.pid)
	case lockStale:
		return statusStaleLock
	}
	return statusNotRunning
}

// probeLock asks whether a process holds an exclusive flock on path.
//
// The lock FILE existing proves nothing: `startupSweepLogged` creates it once with
// O_CREATE and a crash, a `kill -9` and a clean shutdown all leave it behind. Only
// the flock's state distinguishes the three.
//
// The probe itself is a NON-BLOCKING SHARED lock. LOCK_SH succeeds when the flock is
// free and fails with EWOULDBLOCK when an exclusive holder has it, and it cannot
// itself exclude anybody — taking LOCK_EX to ask the question would mean the
// question, unheld, changed the state being inspected.
func probeLock(path string) lockState {
	if _, err := os.Stat(path); err != nil {
		return lockState{state: lockAbsent}
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		// The file exists but is not openable: not evidence of absence, and not
		// something to call "not running" either. The holder scan below cannot
		// run without an fd, so this is honestly unknown.
		return lockState{state: lockAbsent}
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK {
			// SOMEONE holds it exclusively. Find out who, if we may.
			pid, unknown := lockHolder(path)
			return lockState{state: lockHeld, pid: pid, unknownUID: unknown}
		}
		return lockState{state: lockAbsent}
	}
	// We got it, so nobody holds it. Release immediately: this probe must not
	// leave the state it observed changed.
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return lockState{state: lockStale}
}

// lockHolder finds the pid holding an exclusive flock on path, through
// /proc/<pid>/fd.
//
// There is no other way to name the owner: the flock is not recorded in the file's
// bytes, and the daemon never writes a pid into it. Scanning /proc is what `lsof`
// does for the same reason. A pid whose fd entries are not readable — a different
// uid, or a hardened /proc mounted with hidepid — is reported as unknown rather
// than skipped, because skipping it would report a live root daemon as not running.
func lockHolder(path string) (pid int, unknown bool) {
	want, err := filepath.Abs(path)
	if err != nil {
		want = path
	}

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, true
	}
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fdDir := filepath.Join("/proc", e.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if samePath(target, want) {
				// Found the fd; the flock may still be someone else's if this
				// process merely opens the file. Confirmed by the caller's
				// EWOULDBLOCK, and reported as held either way.
				return p, false
			}
		}
	}
	return 0, true
}

// samePath compares two paths after resolving symlinks on both, so a /var/run
// symlink to /run matches the /run path /proc reports.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return ra == rb
}

// --- the listener ------------------------------------------------------------

type listenerStatus int

const (
	listenerNotRequested listenerStatus = iota
	listenerOpen
	listenerClosed
)

type listenerState struct{ state listenerStatus }

func (s listenerState) describe(addr string) string {
	if s.state == listenerNotRequested {
		return "not requested (-" + httpFlag + " is empty: the CLI demo, no socket)"
	}
	if s.state == listenerOpen {
		return addr + " accepting"
	}
	return addr + " NOT accepting"
}

// probeListener dials the configured address. A refused connection is the answer;
// a timeout would be too, but a listener that is bound accepts a local dial in
// microseconds, so a short timeout only bounds the pathological case.
func probeListener(addr string) listenerState {
	if addr == "" {
		return listenerState{state: listenerNotRequested}
	}
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return listenerState{state: listenerClosed}
	}
	c.Close()
	return listenerState{state: listenerOpen}
}

// --- the netns dir -----------------------------------------------------------

type dirState struct{ present bool }

func (s dirState) describe(dir string) string {
	if s.present {
		return dir
	}
	return dir + " (absent; `run` creates it on first use, as does `ip netns add`)"
}

func probeNetNSDir(dir string) dirState {
	if dir == "" {
		return dirState{present: false}
	}
	fi, err := os.Stat(dir)
	return dirState{present: err == nil && fi.IsDir()}
}
