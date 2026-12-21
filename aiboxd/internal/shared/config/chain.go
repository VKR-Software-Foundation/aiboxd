package config

import (
	"flag"
	"fmt"
	"io"
	"os"
)

// This file is the root flag and the ONE order in which the three sources are
// applied.
//
// The shape this replaces had a resolver per setting (resolveAuthToken,
// resolveGIDPolicy, dnsServerList), EACH with its own flag.Visit and its own idea
// of "was it set". A third source in that shape means a third "was it set" in each
// resolver and a fourth place to forget it. Here the sources are applied in ONE
// order by Resolve; each value-carrying flag records the source that wrote it
// (SourceValue, Carried), so every setting-specific reader is a reader of that one
// answer.

// RootFlag is the root flag: `aiboxd -config <path> <command>`.
//
// It is deliberately NOT on the run flag set and it deliberately has NO
// environment fallback. A config path in AIBOXD_CONFIG would be a configuration
// source invisible in `ps` and in the unit file at once, so two `aiboxd run`
// processes under different environments could read different files.
const RootFlag = "config"

// RootEnv names a variable this program must NEVER consult. It exists so a test can
// assert its absence: the negative witness for the rule above.
const RootEnv = "AIBOXD_CONFIG"

// Root is the root's own values, kept apart from the command's so a command that
// configures no adapters (`version`) and one that only reads (`status`) still know
// where the file came from and where a `run` would log.
type Root struct {
	Path    string
	LogFile string
}

// EnvLookup is an environment lookup, so a test states which rung it is on rather
// than inheriting the runner's environment.
type EnvLookup func(string) (string, bool)

// Env is the process environment.
func Env(name string) (string, bool) { return os.LookupEnv(name) }

// Sources is one chain run's inputs.
type Sources struct {
	// RootArgs is the ROOT's argv (`-config <path>`); Args is the command's.
	// Both are parsed here and nowhere else, which is what makes "flags win" true
	// even for a key the file also carried.
	RootArgs []string
	Args     []string
	// Env is the environment lookup. nil means the process environment.
	Env EnvLookup
	// Schema is the keys and tables a file may carry.
	Schema Schema
	// Flags registers the flag set the file and the environment are applied to.
	// It is handed the set so the caller binds its own variables there and reads
	// them from the same struct afterwards.
	Flags func(fs *flag.FlagSet)
	// Environment applies AIBOXD_* onto the flag set, recording SourceEnv. It is
	// called TWICE: once over the file (so the environment beats it) and once
	// after the flags with EnvUnlessSet, so a flag that was set keeps the flag's
	// provenance. The same function serves both because "unset or blank leaves the
	// value in place" is the rule at both points.
	Environment func(fs *flag.FlagSet, env EnvLookup)
	// EnvFlags are the flag names whose variables Environment consults, paired
	// with the variable each fills. A variable whose flag the command line SET is
	// blanked from the second Env pass.
	EnvFlags map[string]string
	// After is the post-chain work: rewriting a default that depends on another
	// value, then the pure policy check every command shares. nil is none.
	After func(fs *flag.FlagSet) error
}

// Resolve runs the chain and returns the root's values.
//
// The precedence is flag > environment > config file > the flag's default,
// implemented by applying the sources in REVERSE (lowest first) and letting each
// higher source overwrite. Nothing here asks "which source won?"; the order of
// application IS the answer, so there is no second precedence rule to drift.
func (s Sources) Resolve() (Root, error) {
	env := s.Env
	if env == nil {
		env = Env
	}
	root, err := ParseRootFlag(s.RootArgs)
	if err != nil {
		return Root{}, err
	}

	fs := newQuietFlagSet()
	s.Flags(fs)

	// Rung 3, from the bottom: the config file, written onto the defaults.
	logFile := ""
	if root.Path != "" {
		doc, err := Read(root.Path)
		if err != nil {
			return root, err
		}
		if logFile, err = Apply(doc, s.Schema, fs); err != nil {
			return root, err
		}
	}

	// Rung 2: the environment, over the file. A variable that is unset (or
	// blank) leaves the file's value in place, because "set but empty" is not a
	// value anybody meant to deploy.
	if s.Environment != nil {
		s.Environment(fs, env)
	}

	// Rung 1, from the top: the flags. Parsed LAST, so each overrides both.
	if err := fs.Parse(s.Args); err != nil {
		return root, usageErr(err)
	}
	if fs.NArg() > 0 {
		return root, usageErr(fmt.Errorf("unexpected argument %q; flags come after the "+
			"command and nothing comes after them", fs.Arg(0)))
	}

	// The flags have just overwritten the values, so the environment's provenance
	// has to be re-recorded for any variable whose flag was NOT set: the readers
	// ask "was this the environment's?" — a question about history, not value.
	if s.Environment != nil && len(s.EnvFlags) > 0 {
		s.Environment(fs, EnvUnlessSet(fs, env, s.EnvFlags))
	}

	root.LogFile = logFile

	if s.After != nil {
		if err := s.After(fs); err != nil {
			return root, err
		}
	}
	return root, nil
}

// ParseRootFlag consumes the root's argv: -config only, and nothing else.
func ParseRootFlag(args []string) (Root, error) {
	rf := newQuietFlagSet()
	path := rf.String(RootFlag, "", "")
	if err := rf.Parse(args); err != nil {
		return Root{}, usageErr(err)
	}
	if rf.NArg() > 0 {
		return Root{}, usageErr(fmt.Errorf("unknown root flag or stray argument %q; the "+
			"root's only flag is -%s, and the command follows it", rf.Arg(0), RootFlag))
	}
	return Root{Path: *path}, nil
}

// newQuietFlagSet is a set that prints nothing of its own: every diagnostic is the
// caller's, in the caller's format.
func newQuietFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	return fs
}

// UsageError marks an error that is the COMMAND LINE's fault, so a dispatcher can
// answer with exit 2 rather than 1. It wraps the underlying message so the flag
// parser's own wording survives.
var UsageError = fmt.Errorf("usage")

// UsageErr wraps err so a dispatcher reports it as a usage failure.
func UsageErr(err error) error { return fmt.Errorf("%w: %w", UsageError, err) }

func usageErr(err error) error { return UsageErr(err) }

// EnvUnlessSet is the environment WITHOUT the variables whose flags were SET.
//
// It is a second pass because the flags are parsed last and overwrite blindly: a
// single pass cannot both let the flag win and remember that the environment was
// the source. The condition is "the flag set does not report the key as SET", which
// is the same question flag.Visit answers — and the one place a comparison against
// a default would be wrong (an explicit -x="" is not the default).
//
// byFlag pairs each flag's name with the VARIABLE it fills. The mapping is stated
// by the caller rather than derived, so a setting with no variable simply does not
// appear.
func EnvUnlessSet(fs *flag.FlagSet, env EnvLookup, byFlag map[string]string) EnvLookup {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return func(name string) (string, bool) {
		for flagName, variable := range byFlag {
			if variable == name && set[flagName] {
				return "", false
			}
		}
		return env(name)
	}
}
