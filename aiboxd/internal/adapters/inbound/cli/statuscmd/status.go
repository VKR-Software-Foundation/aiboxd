package statuscmd

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// This file is `aiboxd status`: the read-only answer to "is the daemon I think I
// started actually up, and what did it decide".
//
// It is READ-ONLY in the strong sense, and that is a test (TestStatusIsReadOnly):
// it does not create the lock file, the chroot base, the log or the netns
// directory. It is what an operator runs when something is wrong, on the
// filesystem they are trying to diagnose, which may well be a read-only mount.
//
// It is also usable as a NON-ROOT: the lock probe is read-only, and a daemon
// running as another uid has unreadable fds. That is reported as "held (holder's
// pid is not readable as this uid)" rather than as "not running", because every
// systemd-started daemon is root and the commonest use of this command is an
// ordinary user asking whether it is alive.

// The report's status words. They are constants so the tests and the output
// agree, and so the wording cannot drift per call site.
const (
	statusNotRunning = "not running"
	statusStaleLock  = "stale (lock file present, no holder)"
)

// statusUsage is `status -h`: the command's own page.
func Usage() string {
	return options.ClientCommandPage("status",
		"Report daemon state; read-only, and usable as a non-root.",
		statusPageFlagSet(),
		[]options.Section{{Header: "CHECKS", Lines: []string{
			"  lock       a live process holds the chroot base's flock",
			"  listener   the configured -http address accepts a TCP connection",
			"  assets     with -backend=real, every required path exists",
			"  netns-dir  first-run information; its absence is not a fault",
		}}}, nil)
}

// quietFlag is `status --quiet`: the exit code is the whole answer.
const quietFlag = "quiet"

// verboseFlag is `status --verbose`: restore the long-form detail.
const verboseFlag = "verbose"

// statusPageFlagSet is `status`'s documented surface: the connection flags a
// daemon client needs, plus --quiet and --verbose.
func statusPageFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterConnectionFlagsInto(fs)
	fs.Bool(quietFlag, false, "print nothing; report by exit status")
	fs.Bool(verboseFlag, false, "show long-form detail")
	return fs
}

func Run(args []string, stdout, stderr io.Writer) int {
	return RunWithConfigPath(args, options.DefaultConfigPath(), stdout, stderr)
}

// RunWithConfigPath is Run with an explicit default config path. An empty
// defaultConfigPath disables discovery.
func RunWithConfigPath(args []string, defaultConfigPath string, stdout, stderr io.Writer) int {
	rootArgs, cmdArgs := options.SplitRootConfig(args)
	rootArgs = options.ApplyDefaultConfig(rootArgs, defaultConfigPath)
	// --quiet and --verbose are status's own flags, so they are declared on
	// this command's set rather than in the shared registration: `run` does not
	// accept them, and resolveConfig would refuse an argv carrying a flag it
	// never declared.
	quiet, verbose, cmdArgs := takeStatusFlags(cmdArgs)
	opts, root, err := options.ResolveConfig(rootArgs, cmdArgs, nil)
	if err != nil {
		return options.ExitFor(stderr, err)
	}

	rep := statusReport{opts: opts, root: root, out: stdout, quiet: quiet, verbose: verbose}

	// The LOCK first: it is the one check that separates "a daemon is running"
	// from "a daemon once ran here".
	rep.lock = ProbeLock(filepath.Join(opts.ChrootBase(), options.LockFileName), defaultProcRoot)

	// The listener second: a live lock with a dead listener is a daemon that is
	// starting, shutting down, or wedged, and the difference from the operator's
	// side is whether the port answers.
	rep.listener = probeListener(opts.HTTPAddr())

	// The assets: REPORTED, all of them, rather than fading at the first. `run`
	// refuses on the first missing asset and never says which of the others are
	// also missing.
	if opts.Backend() == options.BackendReal {
		rep.assetProblems = opts.RealAssetProblems()
		rep.assets = joinErrors(rep.assetProblems)
	}
	rep.netNS = probeNetNSDir(opts.NetNSDir())

	// The credential: WHICH source the daemon would use and, for the file, its
	// path and whether this user can read it — never the value. This is where a
	// generated token is FOUND (the startup line names it once, in a log), and
	// reporting it is read-only: resolveObservedToken stats and stops.
	rep.tokenSource, rep.tokenFile = opts.ResolveObservedToken()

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
		return options.Fail(stderr, rep.fault())
	}
	return options.ExitOK
}

// takeStatusFlags removes --quiet and --verbose from a command's argv and
// reports whether they were set.
//
// They are taken out rather than parsed alongside the settings because they are
// `status`'s alone: resolveConfig declares the settings every command shares, and
// a flag it never declared is a usage error there. Removing them is what keeps the
// shared surface honest without giving `run` flags it ignores.
func takeStatusFlags(cmdArgs []string) (quiet, verbose bool, rest []string) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	fs.Bool(quietFlag, false, "print nothing; report by exit status")
	fs.Bool(verboseFlag, false, "show long-form detail")
	rest = make([]string, 0, len(cmdArgs))
	afterSep := false
	for i := 0; i < len(cmdArgs); i++ {
		arg := cmdArgs[i]
		if afterSep {
			rest = append(rest, arg)
			continue
		}
		if arg == "--" {
			afterSep = true
			rest = append(rest, arg)
			continue
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			rest = append(rest, arg)
			continue
		}
		name, value, hasEq := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if name == quietFlag || name == verboseFlag {
			set := true
			if hasEq {
				b, err := strconv.ParseBool(value)
				if err != nil {
					rest = append(rest, arg)
					continue
				}
				set = b
			}
			if name == quietFlag {
				quiet = set
			} else {
				verbose = set
			}
			continue
		}
		// Keep the token; if it is a non-bool flag with no attached value,
		// keep its following token too so a value of -quiet is not stripped.
		rest = append(rest, arg)
		if hasEq || options.IsBoolFlag(fs, name) {
			continue
		}
		if i+1 < len(cmdArgs) {
			i++
			rest = append(rest, cmdArgs[i])
		}
	}
	return quiet, verbose, rest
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
	if r.opts.HTTPAddr() != "" && r.listener.state != listenerOpen {
		return fmt.Errorf("no daemon is accepting on -%s=%s", options.HTTPFlagName(), r.opts.HTTPAddr())
	}
	if r.daemonExpected() {
		switch r.lock.State {
		case lockHeld:
			// healthy: unreachable, kept for exhaustiveness.
		case lockStale:
			return fmt.Errorf("%s: no process holds it; a daemon exited or was killed "+
				"without releasing %s", statusStaleLock, filepath.Join(r.opts.ChrootBase(), options.LockFileName))
		default:
			return fmt.Errorf("no daemon owns %s (no %s held)", r.opts.ChrootBase(), options.LockFileName)
		}
	}
	return nil
}
