package cli

import (
	"flag"
	"io"
)

// Exit codes shared by the assets command surface.
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
)

// DefaultDir is -dir's default: the daemon's own default relative to the
// working directory.
const DefaultDir = "assets"

// assetsBinary and assetsPathPrefix are the path words every page carries.
const (
	assetsBinary     = "aiboxd"
	assetsPathPrefix = "aiboxd assets "
)

// verbOrder is the order the group page lists the verbs in: the lifecycle an
// operator meets, then help.
var verbOrder = []string{"fetch", "verify", "status", "clean", "help"}

// verb is one row of the group's table.
type verb struct {
	// summary is the COMMANDS block's description column.
	summary string
	// description is the sentence the verb's own NAME line carries.
	description string
	// examples is `<verb> -h`'s EXAMPLES block.
	examples []string
	// flags registers this verb's OWN flags on fs. The group's -dir is already
	// there; a verb must never register one of those.
	flags func(fs *flag.FlagSet)
}

// verbs is the group's table. The run bodies live in the root package's
// dispatch table; this package owns only the command surface.
var verbs = map[string]verb{
	"fetch": {
		summary:     "download, verify, extract and carve every asset",
		description: "Download, verify, extract and carve every asset.",
		examples: []string{
			"  aiboxd assets fetch",
			"  aiboxd assets fetch -dry-run",
			"  aiboxd assets fetch -force",
		},
		flags: registerFetchFlags,
	},
	"verify": {
		summary:     "hash-check every asset; no network, no writes",
		description: "Hash-check every asset; no network, no writes.",
		examples:    []string{"  aiboxd assets verify"},
		flags:       registerVerifyFlags,
	},
	"status": {
		summary:     "report each asset as present/absent and hash-match/mismatch",
		description: "Report each asset as present/absent and hash-match/mismatch.",
		examples: []string{
			"  aiboxd assets status",
			"  aiboxd assets -dir /srv/aiboxd/assets status",
		},
		flags: registerStatusFlags,
	},
	"clean": {
		summary:     "remove what fetch produced; keeps DIR and the archives unless -all",
		description: "Remove what fetch produced; keeps DIR and the archives unless -all.",
		examples: []string{
			"  aiboxd assets clean",
			"  aiboxd assets clean -all",
		},
		flags: registerCleanFlags,
	},
	"help": {
		summary:     "print this page, or one verb's page",
		description: "Print the group's page, or VERB's own page.",
		examples: []string{
			"  aiboxd assets help",
			"  aiboxd assets help clean",
		},
	},
}

// Known reports whether verb is in the group's table.
func Known(name string) bool {
	_, ok := verbs[name]
	return ok
}

// Names lists the table's keys in render order, with any name missing from the
// order list appended so it is still listed (and still dispatched).
func Names() []string {
	names := make([]string, 0, len(verbs))
	for _, name := range verbOrder {
		if _, ok := verbs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range verbs {
		if !contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// groupFlagSet is the group's own registration: the asset root, and the
// -config the root accepts on either side of a group name.
func groupFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet(assetsBinary, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("dir", DefaultDir, "assets root, relative to the working directory; either side of the verb")
	fs.String("config", "", "TOML settings file; either side of the verb")
	return fs
}

// verbFlagSet is a verb's page: the group's flags plus its own.
func verbFlagSet(verbName string) *flag.FlagSet {
	fs := groupFlagSet()
	if v, ok := verbs[verbName]; ok && v.flags != nil {
		v.flags(fs)
	}
	return fs
}

// registerFetchFlags, registerVerifyFlags, registerStatusFlags and
// registerCleanFlags are each verb's OWN registration. They are production code
// rather than test fixtures so the page a reader sees and the set the parser
// uses cannot be given different flags.
func registerFetchFlags(fs *flag.FlagSet) {
	fs.Bool("force", false, "re-download even when the installed file matches its hash")
	fs.Bool("dry-run", false, "print what would be done and do nothing")
}

func registerVerifyFlags(fs *flag.FlagSet) {}

func registerStatusFlags(fs *flag.FlagSet) {}

func registerCleanFlags(fs *flag.FlagSet) {
	fs.Bool("all", false, "also remove the downloaded input archives; the next fetch then requires network")
}

// SubcommandFlagSets is each verb's parse set, keyed by name, built the way the
// command builds it. It is the one source the pages take their OPTIONS block
// from.
func SubcommandFlagSets() map[string]*flag.FlagSet {
	out := make(map[string]*flag.FlagSet, len(verbs))
	for name := range verbs {
		if name == "help" {
			continue
		}
		out[name] = verbFlagSet(name)
	}
	return out
}
