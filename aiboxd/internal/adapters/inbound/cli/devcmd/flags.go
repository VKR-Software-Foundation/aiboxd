package devcmd

import (
	"flag"
	"io"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// This file is the flag surface: the group's flags, the environment fallback,
// and the usage pages. It takes an env func rather than calling os.Getenv so the
// precedence (flag > env > default) is a thing a test can drive.

// Defaults. They are the Makefile's values, so `aiboxd dev check` with no flags
// is `make check` with no variables set.
const (
	// DefaultFloor is COVER_FLOOR (the Makefile's COVER_FLOOR) and the number
	// CONSTRAINTS.md §8 prints. devgate/tests/floor_test.go pins the two
	// together.
	DefaultFloor = 82.0

	// DefaultLdflags is EMPTY on purpose: there is no version to inject any
	// more. The release version lives in one embedded file
	// (versioncmd/VERSION), so a plain `go build` already reports it. The
	// -ldflags flag stays as a pass-through for extra linker flags a run wants
	// (e.g. -s -w); it is not how the version is stamped.
	DefaultLdflags = ""

	defaultGo           = "go"
	defaultGofmt        = "gofmt"
	defaultNode         = "node"
	defaultNpm          = "npm"
	defaultDirAiboxd    = "aiboxd"
	defaultDirConf      = "conformance"
	DefaultDemoDirs     = "demo,demo/agent-probe"
	defaultProtoAI      = "aiboxd/internal/adapters/outbound/runtime/kata/protocols"
	defaultProtoDemoDir = "demo/agent-probe/internal/kata/protocols"
)

// GroupFlags is the group's flag surface after precedence is applied.
type GroupFlags struct {
	Go             string
	Gofmt          string
	Node           string
	Npm            string
	Ldflags        string
	DirAiboxd      string
	DirConformance string
	DirDemo        []string
}

// addGroupFlags registers the group flags on fs, binding each to env when the
// flag is left at its default. The env var is consulted by the CALLER so the
// returned pointer describes what was actually chosen, not what the flag said.
func addGroupFlags(fs *flag.FlagSet) *GroupFlags {
	g := &GroupFlags{}
	fs.StringVar(&g.Go, "go", "", "go binary; AIBOXD_DEV_GO, default go")
	fs.StringVar(&g.Gofmt, "gofmt", "", "gofmt binary; AIBOXD_DEV_GOFMT, default gofmt")
	fs.StringVar(&g.Node, "node", "", "node binary; AIBOXD_DEV_NODE, default node")
	fs.StringVar(&g.Npm, "npm", "", "npm binary; AIBOXD_DEV_NPM, default npm")
	fs.StringVar(&g.Ldflags, "ldflags", "", "extra linker flags for the conformance build (optional; the version is embedded); AIBOXD_DEV_LDFLAGS")
	fs.StringVar(&g.DirAiboxd, "dir-aiboxd", "", "the daemon module directory; default aiboxd")
	fs.StringVar(&g.DirConformance, "dir-conformance", "", "the SDK driver directory; default conformance")
	fs.String("dir-demo", "", "comma-separated demo module dirs; default demo,demo/agent-probe")
	return g
}

// ResolveGroupFlags turns what fs parsed into the effective group values.
//
// PRECEDENCE: an explicit flag wins over its environment variable, which wins
// over the default. The check is `fs.Visit` rather than comparing to the
// default, so passing the default value explicitly is still an explicit choice.
func ResolveGroupFlags(fs *flag.FlagSet, env func(string) string) GroupFlags {
	explicit := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	pick := func(name, envName, def string) string {
		if explicit[name] {
			if f := fs.Lookup(name); f != nil {
				return f.Value.String()
			}
		}
		if e := env(envName); e != "" {
			return e
		}
		return def
	}
	g := GroupFlags{
		Go:             pick("go", "AIBOXD_DEV_GO", defaultGo),
		Gofmt:          pick("gofmt", "AIBOXD_DEV_GOFMT", defaultGofmt),
		Node:           pick("node", "AIBOXD_DEV_NODE", defaultNode),
		Npm:            pick("npm", "AIBOXD_DEV_NPM", defaultNpm),
		Ldflags:        pick("ldflags", "AIBOXD_DEV_LDFLAGS", DefaultLdflags),
		DirAiboxd:      pick("dir-aiboxd", "AIBOXD_DEV_DIR_AIBOXD", defaultDirAiboxd),
		DirConformance: pick("dir-conformance", "AIBOXD_DEV_DIR_CONFORMANCE", defaultDirConf),
	}
	demo := pick("dir-demo", "AIBOXD_DEV_DIR_DEMO", DefaultDemoDirs)
	for _, d := range strings.Split(demo, ",") {
		if d = strings.TrimSpace(d); d != "" {
			g.DirDemo = append(g.DirDemo, d)
		}
	}
	return g
}

// NewGroupFlagSet is an empty parse target with the group flags registered.
func NewGroupFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	addGroupFlags(fs)
	return fs
}

// GroupFlagSet is the group's flags for the page and the completion tables.
func GroupFlagSet() *flag.FlagSet { return NewGroupFlagSet() }

// CheckFlagSet is `dev check`'s flags: the group's plus -floor.
//
// -floor is declared with a one-decimal usage spelling so the help text reads
// `default: 82.0`, matching the Makefile's $(COVER_FLOOR) and CONSTRAINTS.md.
// flag.PrintDefaults renders a float64 default in its shortest exact form, which
// would print a bare `82` and read like an integer to anyone deciding whether
// `-floor 82` and `-floor 82.0` differ.
func CheckFlagSet() *flag.FlagSet {
	fs := NewGroupFlagSet()
	fs.Float64("floor", DefaultFloor, "coverage floor percent for cmd/covercheck, e.g. 82.0")
	return fs
}

// ConformanceFlagSet is `dev conformance`'s flags: the group's, and nothing more.
func ConformanceFlagSet() *flag.FlagSet { return NewGroupFlagSet() }

// checkUsage is `aiboxd dev check -h`.
func checkUsage() string {
	return options.PlainCommandPage("dev check",
		"Run the fast local gate: fmt vet test test-demo check-protos layout-guard cover.",
		CheckFlagSet(), []string{
			"  aiboxd dev check",
			"  aiboxd dev check -floor 83",
		})
}

// conformanceUsage is `aiboxd dev conformance -h`.
func conformanceUsage() string {
	return options.PlainCommandPage("dev conformance",
		"Build aiboxd, start it on a free port and run the real SDK against it end to end.",
		ConformanceFlagSet(), []string{
			"  aiboxd dev conformance",
			"  aiboxd dev conformance -dir-conformance conformance",
		})
}

// parseArgs parses args into fs, reporting a usage error on stderr and returning
// the exit code to use, or -1 when parsing succeeded.
func parseArgs(fs *flag.FlagSet, verb string, args []string, stderr io.Writer) int {
	if err := fs.Parse(args); err != nil {
		options.UsageError(stderr, "aiboxd dev "+verb, err.Error())
		return options.ExitUsage
	}
	return -1
}
