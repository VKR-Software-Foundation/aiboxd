package daemonverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"flag"

	"aiboxd/internal/delivery/client"
)

// This file is the five verbs that drive a RUNNING daemon over its HTTP API:
// `create`, `list`, `get`, `exec` and `stop`, at the TOP LEVEL of the binary.
//
// The defect they close: `aiboxd sandbox ...` (sandbox.go) is in-process, so the
// sandbox a verb creates lives in that one process and a later invocation sees an
// empty list, while `aiboxd status` only dials the listener. An operator who
// wanted to create, inspect or exec into the DAEMON's sandboxes had to use curl by
// hand — and had to know the route shapes, the `sess_` session-id convention and
// the `wait:true` form of the command route to do it.
//
// THE ADDRESS AND THE TOKEN ARE THE EXISTING CHAIN. Both come from
// resolveConfigWith's options — flag, AIBOXD_*, config file — and the credential
// falls back to the token file the daemon writes, through selectedToken. A client
// with its own resolver could disagree with the daemon about which port and which
// credential are in force, which is the bug an operator would spend an hour on.
//
// THE OUTPUT CONVENTIONS ARE `sandbox`'s, verbatim, so an operator learns one set:
//
//	stdout  what was asked for and nothing else (an id, a table, JSON)
//	stderr  what the person should read (confirmation, the empty-list note)
//	exit    0/1/2 as everywhere, except exec, whose process status IS the
//	        command's — see execExitStatus

// daemonVerbFlags is what a daemon verb registers beyond the daemon's own flags.
// It is bound by resolveConfigWith's callback, on the set the chain walks, for the
// same reason options.SandboxVerbFlags is: a flag parsed into a set nobody reads is
// exactly the defect the group was repaired for.
type daemonVerbFlags struct {
	image   string
	project string
	json    bool
	quiet   bool
	help    bool

	// The extended verbs' own flags.
	detach      bool
	attachStdin bool
	noClose     bool
	source      string
	cwd         string
	mode        string

	// sourceSnapshot is create's OTHER source: the snapshot a new
	// sandbox's disk is copied from. It is mutually exclusive with -image.
	sourceSnapshot string
	// sourceSnapshotSet records whether -source-snapshot was WRITTEN, so an
	// explicitly empty one (`-source-snapshot ""`) is refused instead of
	// trimming to nothing and silently falling through to the default image.
	sourceSnapshotSet bool
	// imageSet records whether -image was WRITTEN, which the mutual exclusion
	// needs: vf.image always holds a default, so its value cannot tell an
	// explicit -image from an unwritten one.
	imageSet bool
}

// registerDaemonVerbs binds verb's own flags on fs.
//
// create's -image SHADOWS the daemon's demo -image by name, which
// resolveConfigWith's shadow list performs: run's -image is the image for its one
// demo sandbox, create's is the image to launch, and two bindings on one set panic.
// The verb's default is the one an unwritten flag gets.
//
// THE PAGES ALSO SHOW -http, -auth-token and the rest of the daemon's flags, and
// that is not decoration: those verbs READ the same options the chain resolves, so
// a page that omitted -http would hide the one flag that decides the address. The
// flags are the daemon's registration's (daemonVerbFlagSet prepends it); this
// function adds only what is new.
func registerDaemonVerbs(fs *flag.FlagSet, verb string, vf *daemonVerbFlags) {
	switch verb {
	case "create":
		// -image is bound through a flag.Value rather than fs.StringVar because
		// whether it was WRITTEN is a fact the parser knows and the value does
		// not: the flag always holds the default, and the -source-snapshot
		// exclusion needs "did the operator name an image", not "is it the
		// default".
		fs.Var(newCreateImageValue(&vf.imageSet, &vf.image),
			"image", "image reference to launch")
		// -source-snapshot is bound the same way for the same reason: an
		// EXPLICITLY empty snapshot (`-source-snapshot ""`, `-source-snapshot=`)
		// is a mistake to refuse, not a blank that means "use the default
		// image".
		fs.Var(newCreateSourceSnapshotValue(&vf.sourceSnapshotSet, &vf.sourceSnapshot),
			"source-snapshot", "snapshot id to create from, instead of -image")
		fs.StringVar(&vf.project, "project", daemonDefaultProject,
			"projectId the create route requires")
		fs.BoolVar(&vf.json, options.JSONFlagName, false, "print the sandbox as JSON")
	case "list":
		fs.BoolVar(&vf.quiet, options.SandboxQuietFlag, false, "print only the id, one per line")
		fs.BoolVar(&vf.json, options.JSONFlagName, false, "print the daemon's JSON response")
	case "get", "stop", "start":
		fs.BoolVar(&vf.json, options.JSONFlagName, false, "print the daemon's JSON response")
	case "exec":
		fs.BoolVar(&vf.detach, "detach", false, "start detached and print the command id")
		fs.BoolVar(&vf.attachStdin, "stdin", false, "attach stdin to a detached command")
		fs.BoolVar(&vf.json, options.JSONFlagName, false, "print the detached command as JSON")
	case "stdin":
		fs.BoolVar(&vf.noClose, "no-close", false, "leave the command's stdin open")
		fs.BoolVar(&vf.json, options.JSONFlagName, false, "print the daemon's JSON response")
	case "logs":
		fs.BoolVar(&vf.json, options.JSONFlagName, false, "write the raw NDJSON records")
	case "fs write":
		fs.StringVar(&vf.source, "source", "-", "local file to upload, or - for stdin")
		fs.StringVar(&vf.cwd, "cwd", "", "absolute base directory inside the sandbox")
		fs.StringVar(&vf.mode, "mode", "0644", "file mode in octal, for example 0755")
	case "fs read", "fs mkdir":
		fs.StringVar(&vf.cwd, "cwd", "", "absolute base directory inside the sandbox")
	}
	fs.BoolVar(&vf.help, "h", false, "print this command's page")
	fs.BoolVar(&vf.help, "help", false, "print this command's page")
}

// createImageValue is create's -image: a string that also records whether the
// flag was written.
//
// The value is seeded with defaultCreateImage by newCreateImageValue, which is
// what puts the default on the page's "default:" line (flag.PrintDefaults prints
// a flag.Value's default through its String, which is that seed — an empty seed
// would print the zero value and claim the flag has no default).
type createImageValue struct {
	set   *bool
	value *string
}

func (v *createImageValue) String() string { return *v.value }

func (v *createImageValue) Set(s string) error {
	*v.value = s
	*v.set = true
	return nil
}

// newCreateImageValue seeds value with the default and returns the binding.
func newCreateImageValue(set *bool, value *string) *createImageValue {
	*value = defaultCreateImage
	return &createImageValue{set: set, value: value}
}

// createSourceSnapshotValue is create's -source-snapshot: a string that also
// records whether the flag was written.
//
// It exists so `-source-snapshot ""` can be REFUSED rather than mistaken for an
// unwritten flag. Without the record the value trims to nothing, the snapshot
// branch is skipped, and create falls through to the default image — the verb
// then launches an image sandbox for an operator who asked for a snapshot, and
// that sandbox is real and must be found and stopped.
type createSourceSnapshotValue struct {
	set   *bool
	value *string
}

func (v *createSourceSnapshotValue) String() string { return *v.value }

func (v *createSourceSnapshotValue) Set(s string) error {
	*v.value = s
	*v.set = true
	return nil
}

// newCreateSourceSnapshotValue returns the binding. Its seed is the empty string
// the flag always had, so the page's default is unchanged.
func newCreateSourceSnapshotValue(set *bool, value *string) *createSourceSnapshotValue {
	*value = ""
	return &createSourceSnapshotValue{set: set, value: value}
}

// daemonDefaultProject is the projectId `create` sends when -project is absent.
//
// The route REQUIRES a non-empty projectId and rejects the body without one, but
// nothing in this backend groups sandboxes by project: it is a field of the Vercel
// API a single-tenant daemon does not use. A constant is therefore the honest
// value, and -project exists for a deployment that fronts several.
const daemonDefaultProject = "prj_aiboxd"

// daemonVerbShadow is the names the verb will register for itself, so the daemon's
// registration skips them rather than panicking on the second binding.
func daemonVerbShadow(verb string) []string {
	fs := options.NewFlagSet()
	registerDaemonVerbs(fs, verb, &daemonVerbFlags{})
	var names []string
	fs.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })
	return names
}

// daemonVerbFlagSet is a verb's PAGE: what the parse path binds, plus the verb's
// own. A page rendered from this set cannot document a flag the parser rejects,
// nor omit one it accepts.
//
// THE DAEMON'S SET IS THE RIGHT ONE, even though these verbs act on only some of
// its flags. The chain is shared — a config file written for `run` must load here —
// so -backend, -dns and the rest ARE accepted and ARE what the shared config file's
// keys parse into; a page that hid them would hide the keys a shared file may carry
// and fail the "every registered flag is documented" rule. What these verbs do NOT
// do with them is stated once, in CONNECTION.
//
// The daemon's registration SKIPS the verb's names (registerFlagsExcept), the same
// rule the parse path follows (daemonVerbShadow): create's -image and run's -image
// are two settings, and binding both on one set panics — on the page exactly as on
// the parser.
func daemonVerbFlagSet(verb string) *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterFlagsExcept(fs, daemonVerbShadow(verb))
	registerDaemonVerbs(fs, verb, &daemonVerbFlags{})
	return fs
}

// daemonInvocation is one resolved verb: the client, the verb's flags and its
// positional arguments.
type daemonInvocation struct {
	verb   string
	client *client.Client
	flags  *daemonVerbFlags
	args   []string
	// tokenPath is the file the daemon's credential lives in. It is carried so a
	// rejected credential can name the copy that is stale.
	tokenPath string
}
