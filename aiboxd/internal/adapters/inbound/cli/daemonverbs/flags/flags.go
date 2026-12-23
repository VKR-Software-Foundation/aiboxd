package flags

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"
	"fmt"
	"strings"

	wireclient "aiboxd/internal/adapters/outbound/client"
)

// This file registers the flags of every verb that drives a RUNNING daemon over
// its HTTP API: `create`, `list`, `get`, `exec`, `stop`, `start`, `delete`,
// `stdin`, `logs` and the `fs` verbs, at the TOP LEVEL of the binary and under
// `aiboxd sandbox`.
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

// Flags is what a daemon verb registers beyond the daemon's own flags.
// It is bound by resolveConfigWith's callback, on the set the chain walks, for the
// same reason options.SandboxVerbFlags is: a flag parsed into a set nobody reads is
// exactly the defect the group was repaired for.
type Flags struct {
	Image   string
	Project string
	JSON    bool
	Quiet   bool
	Help    bool

	// The extended verbs' own flags.
	Detach      bool
	AttachStdin bool
	NoClose     bool
	Source      string
	Cwd         string
	Mode        string

	// delete's own flags.
	Force           bool
	OrphanSnapshots bool

	// SourceSnapshot is create's OTHER source: the snapshot a new
	// sandbox's disk is copied from. It is mutually exclusive with -image.
	SourceSnapshot string
	// SourceSnapshotSet records whether -source-snapshot was WRITTEN, so an
	// explicitly empty one (`-source-snapshot ""`) is refused instead of
	// trimming to nothing and silently falling through to the default image.
	SourceSnapshotSet bool
	// ImageSet records whether -image was WRITTEN, which the mutual exclusion
	// needs: vf.Image always holds a default, so its value cannot tell an
	// explicit -image from an unwritten one.
	ImageSet bool
	// Env is create's repeatable -env KEY=VALUE: the create-time environment.
	// A repeated KEY keeps its LAST value; nil means no -env was given.
	Env map[string]string
}

// Register binds verb's own flags on fs.
//
// create's -image SHADOWS the daemon's demo -image by name, which
// resolveConfigWith's shadow list performs: run's -image is the image for its one
// demo sandbox, create's is the image to launch, and two bindings on one set panic.
// The verb's default is the one an unwritten flag gets.
//
// THE PAGES ALSO SHOW -http, -auth-token and the rest of the daemon's flags, and
// that is not decoration: those verbs READ the same options the chain resolves, so
// a page that omitted -http would hide the one flag that decides the address. The
// flags are the daemon's registration's (FlagSet prepends it); this
// function adds only what is new.
func Register(fs *flag.FlagSet, verb string, vf *Flags) {
	registerVerbFlags(fs, verb, vf)
}

// canonicalVerb maps a verb key to the top-level verb whose flags it binds, so
// the `sandbox` group's verbs and the top-level verbs share one registration.
func canonicalVerb(verb string) string {
	rest, ok := strings.CutPrefix(verb, "sandbox ")
	if !ok {
		return verb
	}
	switch rest {
	case "ls", "list", "ps":
		return "list"
	case "inspect", "get":
		return "get"
	}
	return rest
}

// registerVerbFlags binds verb's own flags on fs, plus its -h/-help switches.
func registerVerbFlags(fs *flag.FlagSet, verb string, vf *Flags) {
	switch canonicalVerb(verb) {
	case "create":
		// -image is bound through a flag.Value rather than fs.StringVar because
		// whether it was WRITTEN is a fact the parser knows and the value does
		// not: the flag always holds the default, and the -source-snapshot
		// exclusion needs "did the operator name an image", not "is it the
		// default".
		fs.Var(newCreateImageValue(&vf.ImageSet, &vf.Image),
			"image", "image reference to launch")
		// -source-snapshot is bound the same way for the same reason: an
		// EXPLICITLY empty snapshot (`-source-snapshot ""`, `-source-snapshot=`)
		// is a mistake to refuse, not a blank that means "use the default
		// image".
		fs.Var(newCreateSourceSnapshotValue(&vf.SourceSnapshotSet, &vf.SourceSnapshot),
			"source-snapshot", "snapshot id to create from, instead of -image")
		fs.Var(newCreateEnvValue(&vf.Env),
			"env", "environment variable KEY=VALUE, repeatable")
		fs.StringVar(&vf.Project, "project", daemonDefaultProject,
			"projectId the create route requires")
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print the sandbox as JSON")
	case "list":
		fs.BoolVar(&vf.Quiet, options.SandboxQuietFlag, false, "print only the id, one per line")
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print the daemon's JSON response")
	case "get", "stop", "start":
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print the daemon's JSON response")
	case "delete":
		fs.BoolVar(&vf.Force, "force", false, "delete a running sandbox, stopping it as part of the delete")
		fs.BoolVar(&vf.OrphanSnapshots, "orphan-snapshots", false,
			"delete snapshots captured from this sandbox that no other sandbox references")
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print the daemon's JSON response")
	case "exec":
		fs.BoolVar(&vf.Detach, "detach", false, "start detached and print the command id")
		fs.BoolVar(&vf.AttachStdin, "stdin", false, "attach stdin to a detached command")
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print the detached command as JSON")
	case "stdin":
		fs.BoolVar(&vf.NoClose, "no-close", false, "leave the command's stdin open")
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "print the daemon's JSON response")
	case "logs":
		fs.BoolVar(&vf.JSON, options.JSONFlagName, false, "write the raw NDJSON records")
	case "fs write":
		fs.StringVar(&vf.Source, "source", "-", "local file to upload, or - for stdin")
		fs.StringVar(&vf.Cwd, "cwd", "", "absolute base directory inside the sandbox")
		fs.StringVar(&vf.Mode, "mode", "0644", "file mode in octal, for example 0755")
	case "fs read", "fs mkdir":
		fs.StringVar(&vf.Cwd, "cwd", "", "absolute base directory inside the sandbox")
	}
	fs.BoolVar(&vf.Help, "h", false, "print this command's page")
	fs.BoolVar(&vf.Help, "help", false, "print this command's page")
}

// createImageValue is create's -image: a string that also records whether the
// flag was written.
//
// The value is seeded with DefaultCreateImage by newCreateImageValue, which is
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
	*value = DefaultCreateImage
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

// createEnvValue is create's repeatable -env KEY=VALUE: a flag.Value that
// accumulates into a map, so a repeated KEY keeps its LAST value. Malformed
// entries (no '='), an empty KEY (=value) and a KEY outside
// [A-Za-z_][A-Za-z0-9_]* are refused at parse time, before any request; an
// empty VALUE (KEY=) is legal, and a VALUE may hold '=', spaces and newlines
// because the entry splits at the FIRST '='.
type createEnvValue struct {
	env *map[string]string
}

func (v *createEnvValue) String() string { return "" }

func (v *createEnvValue) Set(s string) error {
	key, value, ok := strings.Cut(s, "=")
	if !ok {
		return fmt.Errorf("-env needs KEY=VALUE, got %q", s)
	}
	if key == "" {
		return fmt.Errorf("-env needs a variable name before '='")
	}
	if !validEnvKey(key) {
		return fmt.Errorf("-env key %q is invalid: keys must match [A-Za-z_][A-Za-z0-9_]*", key)
	}
	if *v.env == nil {
		*v.env = map[string]string{}
	}
	(*v.env)[key] = value
	return nil
}

// validEnvKey applies the POSIX-ish name rule [A-Za-z_][A-Za-z0-9_]*. It
// rejects '=' (the entry separator), NUL, whitespace, control characters and
// shell-hostile punctuation, which is what keeps the KEY safe to join into an
// OCI env entry verbatim.
func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		switch {
		case c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
		case i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return true
}

// newCreateEnvValue returns the binding. Its seed is empty, so the page's
// default is unchanged.
func newCreateEnvValue(env *map[string]string) *createEnvValue {
	return &createEnvValue{env: env}
}

// daemonDefaultProject is the projectId `create` sends when -project is absent.
//
// The route REQUIRES a non-empty projectId and rejects the body without one, but
// nothing in this backend groups sandboxes by project: it is a field of the Vercel
// API a single-tenant daemon does not use. A constant is therefore the honest
// value, and -project exists for a deployment that fronts several.
const daemonDefaultProject = "prj_aiboxd"

// DefaultCreateImage is create's -image default: the image an unwritten flag
// launches.
const DefaultCreateImage = "alpine:3.20"

// Shadow is the names the verb will register for itself, so the daemon's
// registration skips them rather than panicking on the second binding.
func Shadow(verb string) []string {
	fs := options.NewFlagSet()
	Register(fs, verb, &Flags{})
	var names []string
	fs.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })
	return names
}

// FlagSet is a verb's PAGE: what the parse path binds, plus the verb's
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
// rule the parse path follows (Shadow): create's -image and run's -image
// are two settings, and binding both on one set panics — on the page exactly as on
// the parser.
func FlagSet(verb string) *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterFlagsExcept(fs, Shadow(verb))
	Register(fs, verb, &Flags{})
	return fs
}

// PageFlagSet is a verb's PAGE: the connection flags a client verb actually
// reads, plus the verb's own. Daemon start settings (-backend, -dns, ...) are
// accepted by the shared parser but are not this verb's settings, so they stay
// off its page.
func PageFlagSet(verb string) *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterConnectionFlagsInto(fs)
	registerVerbFlags(fs, verb, &Flags{})
	return fs
}

// Invocation is one resolved verb: the client, the verb's flags and its
// positional arguments.
type Invocation struct {
	Verb   string
	Client *wireclient.Client
	Flags  *Flags
	Args   []string
	// TokenPath is the file the daemon's credential lives in. It is carried so a
	// rejected credential can name the copy that is stale.
	TokenPath string
}
