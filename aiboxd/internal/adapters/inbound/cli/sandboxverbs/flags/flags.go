package flags

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"

	"aiboxd/internal/domain/sandbox"
)

// This file binds the sandbox GROUP's flags and the per-verb flag sets the group
// pages are rendered from.
//
// It is separate from sandbox.go because flag registration is the one thing a
// page and a parse must agree on: the set a page is drawn from and the set the
// values are read from are the same names, and keeping them in one file makes
// that agreement checkable at a glance.
// --- flags -------------------------------------------------------------------

// The guest a `create` launches when neither -image nor -vcpus is given are the
// same values as the daemon's single-sandbox path (options.RegisterDemoFlags), so
// `sandbox create` and `run` launch the same guest when neither is told
// otherwise. They are these constants rather than a second pair of literals.
const (
	DefaultDemoImage = "alpine:3.20"
	DefaultDemoVCPUs = 1
)

// registerCreateFlags binds create's flags.
//
// -memory is create's own name for run's -mem because a create spells the unit
// out (`-memory 512` reads as MiB; `-mem 512` needs the page). -image and -vcpus
// are the daemon's names, so an operator who knows one knows the other and a
// config file's `image` key means the same thing to both.
//
// ALL THREE ARE BOUND HERE, and the chain's registration skips them on this path
// (see invoke.New). That is what keeps the page honest: the set the page is
// rendered from and the set the values are read from are the same three names.
func registerCreateFlags(fs *flag.FlagSet, o *options.SandboxCreateOptions) {
	fs.StringVar(&o.Image, "image", DefaultDemoImage, "image reference to launch")
	fs.IntVar(&o.Memory, "memory", sandbox.MinMemoryMiB, "guest memory in MiB")
	fs.IntVar(&o.VCPUs, "vcpus", DefaultDemoVCPUs, "guest vCPU count")
}

// JSONFlag is the machine-readable switch on list, get and create.
const JSONFlag = options.JSONFlagName

// sandboxQuietFlag is the ids-only switch on list and get. It is NOT status's
// quietFlag (-quiet, a different command's spelling of a different idea), so the two
// cannot be confused by a reader or by a future rename.
const sandboxQuietFlag = options.SandboxQuietFlag

// registerQuietFlag binds -q for the verbs whose output a script reads.
//
// It is registered on the verb, not the group, for the same reason -json is: a
// group flag would parse for every verb, and `exec -q` would then accept a setting
// that changes nothing.
func registerQuietFlag(fs *flag.FlagSet, o *options.SandboxCreateOptions) {
	fs.BoolVar(&o.Quiet, sandboxQuietFlag, false, "print only the id, one per line")
}

func verbTakesJSON(verb string) bool {
	switch verb {
	case "create", "list", "get", "stop":
		return true
	}
	return false
}

func defaultCreateOptions() *options.SandboxCreateOptions {
	return &options.SandboxCreateOptions{
		Image:  DefaultDemoImage,
		Memory: sandbox.MinMemoryMiB,
		VCPUs:  DefaultDemoVCPUs,
	}
}

// registerVerbValues binds verb's own flags and -json on fs. It does not bind
// -h/-help: the page set and the parse set differ on that one pair.
func registerVerbValues(fs *flag.FlagSet, verb string, vf *options.SandboxVerbFlags) {
	switch verb {
	case "create":
		vf.Create = &options.SandboxCreateOptions{}
		registerCreateFlags(fs, vf.Create)
	case "list", "get":
		vf.Create = defaultCreateOptions()
		registerQuietFlag(fs, vf.Create)
	}
	if verbTakesJSON(verb) {
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print JSON")
	}
}

// RegisterVerb binds verb's own flags, -json and the -h pair on fs, filling vf
// with the values the parse chain reads.
func RegisterVerb(fs *flag.FlagSet, verb string, vf *options.SandboxVerbFlags) {
	registerVerbValues(fs, verb, vf)
	fs.BoolVar(&vf.Help, "h", false, "print this verb's page")
	fs.BoolVar(&vf.Help, "help", false, "print this verb's page")
}

// RegisterGroupFlags binds the group's own flags on fs.
func RegisterGroupFlags(fs *flag.FlagSet) *options.Options {
	return options.RegisterSandboxGroupFlags(fs)
}

// GroupFlagSet is the page's and SplitArgs' view of the group's
// own flags: exactly the settings a verb of this group acts on, and nothing that
// belongs to the daemon.
// IT IS NOT THE PARSE TARGET. Parsing happens in options.ResolveConfigWith, on the set the
// configuration chain walks, so a flag can never be written into a set nobody
// reads. This set exists to RENDER the page and to answer "is this token a flag
// and does it take a value", which are questions about the registration rather
// than about a particular argv.
//
// -config IS NOT HERE. It is the ROOT's flag (options.RootFlagSet); options.ResolveConfigWith is
// its only reader, and options.SplitRootConfig moves it into the root's argv from
// whichever side of the group name it was written.
//
// The daemon-only flags are deliberately absent: -http, -auth-token and
// -image-map describe a served daemon, -exec/-mem describe run's single demo
// sandbox, and chroot/cache/netns are claimed only by the serving path. No verb
// here binds a socket or owns a jail, so registering them would document settings
// that do nothing.
func GroupFlagSet() (*flag.FlagSet, *options.Options) {
	fs := options.NewFlagSet()
	o := RegisterGroupFlags(fs)
	return fs, o
}

// VerbFlagSet is a verb's page: the group's flags plus its own.
func VerbFlagSet(verb string) *flag.FlagSet {
	fs, _ := GroupFlagSet()
	registerVerbValues(fs, verb, &options.SandboxVerbFlags{})
	return fs
}
