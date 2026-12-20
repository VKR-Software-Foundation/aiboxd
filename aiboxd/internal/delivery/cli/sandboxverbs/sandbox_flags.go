package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"flag"

	"aiboxd/internal/contexts/sandbox"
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
	defaultDemoImage = "alpine:3.20"
	defaultDemoVCPUs = 1
)

// registerSandboxCreateFlags binds create's flags.
//
// -memory is create's own name for run's -mem because a create spells the unit
// out (`-memory 512` reads as MiB; `-mem 512` needs the page). -image and -vcpus
// are the daemon's names, so an operator who knows one knows the other and a
// config file's `image` key means the same thing to both.
//
// ALL THREE ARE BOUND HERE, and the chain's registration skips them on this path
// (see newSandboxInvocation). That is what keeps the page honest: the set the page
// is rendered from and the set the values are read from are the same three names.
func registerSandboxCreateFlags(fs *flag.FlagSet, o *options.SandboxCreateOptions) {
	fs.StringVar(&o.Image, "image", defaultDemoImage, "image reference to launch")
	fs.IntVar(&o.Memory, "memory", sandbox.MinMemoryMiB, "guest memory in MiB")
	fs.IntVar(&o.VCPUs, "vcpus", defaultDemoVCPUs, "guest vCPU count")
}

// JSONFlag is the machine-readable switch on list, get and create.
const JSONFlag = options.JSONFlagName

// sandboxQuietFlag is the ids-only switch on list and get. It is NOT status's
// quietFlag (-quiet, a different command's spelling of a different idea), so the two
// cannot be confused by a reader or by a future rename.
const sandboxQuietFlag = options.SandboxQuietFlag

// registerSandboxQuietFlag binds -q for the verbs whose output a script reads.
//
// It is registered on the verb, not the group, for the same reason -json is: a
// group flag would parse for every verb, and `exec -q` would then accept a setting
// that changes nothing.
func registerSandboxQuietFlag(fs *flag.FlagSet, o *options.SandboxCreateOptions) {
	fs.BoolVar(&o.Quiet, sandboxQuietFlag, false, "print only the id, one per line")
}

// verbOwnsCreateFlags reports whether verb registers create's resource flags
// (-image/-memory/-vcpus) rather than only a verb flag like -q.
//
// It is read from the TABLE, so a verb that gains or loses create's flags cannot
// make this stale: the same registration renders the page and decides here.
func verbOwnsCreateFlags(verb string) bool {
	probe := options.NewFlagSet()
	v, ok := sandboxVerbs[verb]
	if !ok || v.flags == nil {
		return false
	}
	v.flags(probe, &options.SandboxCreateOptions{})
	return probe.Lookup("image") != nil
}

// sandboxGroupFlagSet is the page's and splitSandboxArgs' view of the group's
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
func sandboxGroupFlagSet() (*flag.FlagSet, *options.Options) {
	fs := options.NewFlagSet()
	o := options.RegisterSandboxGroupFlags(fs)
	return fs, o
}

// sandboxVerbFlagSet is a verb's page: the group's flags plus its own.
func sandboxVerbFlagSet(verb string) *flag.FlagSet {
	fs, _ := sandboxGroupFlagSet()
	if v, ok := sandboxVerbs[verb]; ok && v.flags != nil {
		v.flags(fs, &options.SandboxCreateOptions{})
	}
	if sandboxVerbs[verb].json {
		fs.Bool(options.JSONFlagName, false, "print JSON")
	}
	return fs
}
