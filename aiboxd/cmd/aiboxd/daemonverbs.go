package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"aiboxd/internal/cliui"
	"aiboxd/internal/daemonclient"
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
// same reason sandboxVerbFlags is: a flag parsed into a set nobody reads is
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
		fs.BoolVar(&vf.json, jsonFlag, false, "print the sandbox as JSON")
	case "list":
		fs.BoolVar(&vf.quiet, sandboxQuietFlag, false, "print only the id, one per line")
		fs.BoolVar(&vf.json, jsonFlag, false, "print the daemon's JSON response")
	case "get", "stop", "start":
		fs.BoolVar(&vf.json, jsonFlag, false, "print the daemon's JSON response")
	case "exec":
		fs.BoolVar(&vf.detach, "detach", false, "start detached and print the command id")
		fs.BoolVar(&vf.attachStdin, "stdin", false, "attach stdin to a detached command")
		fs.BoolVar(&vf.json, jsonFlag, false, "print the detached command as JSON")
	case "stdin":
		fs.BoolVar(&vf.noClose, "no-close", false, "leave the command's stdin open")
		fs.BoolVar(&vf.json, jsonFlag, false, "print the daemon's JSON response")
	case "logs":
		fs.BoolVar(&vf.json, jsonFlag, false, "write the raw NDJSON records")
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
	fs := newFlagSet()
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
	fs := newFlagSet()
	registerFlagsExcept(fs, daemonVerbShadow(verb))
	registerDaemonVerbs(fs, verb, &daemonVerbFlags{})
	return fs
}

// daemonInvocation is one resolved verb: the client, the verb's flags and its
// positional arguments.
type daemonInvocation struct {
	verb   string
	client *daemonclient.Client
	flags  *daemonVerbFlags
	args   []string
	// tokenPath is the file the daemon's credential lives in. It is carried so a
	// rejected credential can name the copy that is stale.
	tokenPath string
}

// newDaemonInvocation resolves argv into a client and the verb's arguments.
//
// THE ORDER MATTERS. The positional argument (a NAME, or the command after `--`) is
// lifted FIRST, because the flag package stops at the first positional and
// `aiboxd get sb-7 -json` would otherwise leave -json unparsed. Then the whole
// chain is applied — config file, AIBOXD_*, flags — and only then are the address
// and the credential read from it.
func newDaemonInvocation(verb string, args []string) (*daemonInvocation, error) {
	// The probe is the verb's PAGE: the daemon's flags plus the verb's own, so a
	// positional splitter that walks the flags knows every bool/non-bool flag the
	// parser will later meet (a new bool flag must not swallow the next token as
	// its value, and a new value flag must).
	probe := daemonVerbFlagSet(verb)

	var positional []string
	switch verb {
	case "exec":
		// The top-level exec names `aiboxd` in its usage, not `aiboxd sandbox`,
		// which is why the splitter takes the prefix rather than hard-coding the
		// group.
		name, argv, head, err := splitExecArgsWithFlags(args, verb, probe,
			"aiboxd "+verb, "aiboxd "+verb+" NAME -- CMD [ARG...]")
		if err != nil {
			return nil, err
		}
		if name != "" {
			positional = append([]string{name}, argv...)
		}
		args = head
	case "get", "stop", "start":
		names, rest := splitNameArg(args, probe)
		positional = names
		args = rest
	case "stdin", "logs", "fs write", "fs read", "fs mkdir":
		// Two positionals: NAME and then CMDID (stdin, logs) or PATH (fs write,
		// fs read, fs mkdir). splitNameArg is run twice against the same probe so
		// flags may sit anywhere around either.
		names, rest := splitNameArg(args, probe)
		positional = names
		args = rest
		if len(names) == 1 {
			second, rest2 := splitNameArg(args, probe)
			if len(second) > 0 {
				positional = append(positional, second...)
				args = rest2
			}
		}
	}

	rootArgs, verbArgs := splitRootConfig(args)
	verbSet := &daemonVerbFlags{}
	opts, _, _, err := resolveConfigWith(rootArgs, verbArgs, nil, daemonVerbShadow(verb),
		func(fs *flag.FlagSet) *sandboxVerbFlags {
			registerDaemonVerbs(fs, verb, verbSet)
			return &sandboxVerbFlags{}
		})
	if err != nil {
		return nil, err
	}

	// A page is answered only after the flags beside it have been parsed and the
	// chain applied, which is the group's policy: a page printed for an argv that
	// does not parse teaches that a typo is harmless.
	if verbSet.help {
		return &daemonInvocation{verb: verb, flags: verbSet, args: positional}, nil
	}

	addr, token, tokenPath, err := daemonDialTarget(opts)
	if err != nil {
		return nil, err
	}
	return &daemonInvocation{
		verb:      verb,
		client:    daemonclient.New(addr, token, nil),
		flags:     verbSet,
		args:      positional,
		tokenPath: tokenPath,
	}, nil
}

// daemonDialTarget reads the address and the credential out of the resolved
// options.
//
// THE ADDRESS DEFAULTS TO THE DAEMON'S STANDARD ONE. The chain is -http, then
// AIBOXD_HTTP, then the config file's `http`, then defaultDaemonAddr — the address
// the example config and the unit use — so `aiboxd list` against the installed
// service needs no flag and no environment. (Only these verbs take the default;
// `run` treats an empty -http as "do not serve".)
//
// The token goes to whatever LISTENS at the resolved address, the default
// included, so a process that binds 127.0.0.1:8081 while the daemon is down
// receives the client's credential.
//
// THE CREDENTIAL ORDER IS THE DAEMON'S: a supplied source (flag, environment,
// config file) wins, and with none of them the token FILE is read — the same file
// `run` generates and `status` reports. selectedToken IS that decision rather than
// a second copy of it, so a token the daemon generated is the one the client
// presents with no flag passed.
//
// The refusal names the sources, because "unauthorized" sends an operator looking
// at the wrong thing when the real fault is a stale copy.
func daemonDialTarget(opts *options) (addr, token, tokenPath string, err error) {
	addr = strings.TrimSpace(opts.httpAddr.value)
	if addr == "" {
		addr = defaultDaemonAddr
	}
	tokenPath = defaultTokenPath()
	if src, supplied := opts.selectedToken(); src != tokenSourceNone {
		return addr, supplied, tokenPath, nil
	}
	fileToken, fileErr := readTokenFileForClient(tokenPath)
	if fileErr != nil {
		return "", "", "", fmt.Errorf("no bearer token: pass -%s, set %s, put `%s = ` in the "+
			"config file, or let `aiboxd run` generate the token file %s (%v)",
			authTokenFlag, authTokenEnv, authTokenFlag, tokenPath, fileErr)
	}
	return addr, fileToken, tokenPath, nil
}

// defaultDaemonAddr is the address the daemon-client verbs dial when neither the
// flag, the variable nor the config file names one: the port the example config
// and the unit use (`contrib/aiboxd.service`).
const defaultDaemonAddr = "127.0.0.1:8081"

// readTokenFileForClient reads a generated token. `run` writes it 0600, one value;
// this only READS, because a client must never mint a credential — a client that
// generated one would present a token no daemon accepts and report it as a 401.
func readTokenFileForClient(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return tok, nil
}

// withCredentialHint wraps a rejected-credential error with the chain that was
// tried, so the operator is sent to the file the DAEMON is serving.
//
// errors.Is(err, &daemonclient.Error{Code: daemonclient.CodeUnauthorized}) still
// matches through the wrap, and the daemon's own message survives inside it.
func withCredentialHint(err error, tokenPath string) error {
	if err == nil {
		return nil
	}
	if !errors.Is(err, &daemonclient.Error{Code: daemonclient.CodeUnauthorized}) {
		return err
	}
	return fmt.Errorf("%w\nThe daemon accepts its own credential: -%s, then %s, then the "+
		"config file, and a generated one in %s. Compare against that file",
		err, authTokenFlag, authTokenEnv, tokenPath)
}

// currentSession resolves a sandbox NAME to its CURRENT session id, which is what
// every session route is addressed with.
//
// The session id is not the sandbox's name: the routes take `sessions/{sessionID}`
// (handlers_command.go, handlers_fs_read_mkdir.go), and the id is minted per
// sandbox. A sandbox with no current session has nothing to address, and the two
// failures are told apart so an operator gets the file to look at (the credential
// hint) or the fact to act on (no session).
func currentSession(ctx context.Context, inv *daemonInvocation, name string) (string, error) {
	sb, err := inv.client.Get(ctx, name)
	if err != nil {
		return "", withCredentialHint(err, inv.tokenPath)
	}
	if sb.CurrentSessionID == "" {
		return "", fmt.Errorf("sandbox %s has no current session, so there is nothing to "+
			"address", name)
	}
	return sb.CurrentSessionID, nil
}

// --- create -------------------------------------------------------------------

// createCmd is `aiboxd create`: one sandbox on the RUNNING daemon.
//
// STDOUT CARRIES THE ID ALONE, matching `sandbox create`: `id=$(aiboxd create)` is
// why the verb exists in a shell, and a sentence on stdout would break it. The
// human line goes to stderr, where it is read and not parsed.
func createCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("create", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("create"))
		return exitOK
	}
	req, sourceDesc, err := createRequestFor(inv.flags)
	if err != nil {
		return exitFor(stderr, usageErr(err))
	}
	sb, err := inv.client.Create(context.Background(), req)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := writeJSON(stdout, sb); err != nil {
			return daemonFail(stderr, err)
		}
		return exitOK
	}
	fmt.Fprintln(stdout, sb.Name)
	fmt.Fprintf(stderr, "created %s: session=%s status=%s %s=%s\n",
		sb.Name, sb.CurrentSessionID, sb.Status, sourceDesc.kind, sourceDesc.value)
	return exitOK
}

// createSource is what the create request was built FROM, for the human line.
type createSource struct {
	kind  string
	value string
}

// createRequestFor turns the verb's flags into the create body.
//
// -image and -source-snapshot are ALTERNATIVE sources, and both together is a
// usage error rather than a precedence rule: the route refuses an image beside a
// source, and a CLI that silently picked one would send a create the operator did
// not ask for.
//
// A snapshot create sends `source` and NO image at all, because the route's check
// is on the image STRING: an empty `image:""` key is still a second source to a
// server that keys on presence, and the SDK's own create sends image only when
// the caller set one (api-client.js:169-198).
func createRequestFor(vf *daemonVerbFlags) (daemonclient.CreateRequest, createSource, error) {
	req := daemonclient.CreateRequest{ProjectID: vf.project}
	snapshotID := strings.TrimSpace(vf.sourceSnapshot)
	image := strings.TrimSpace(vf.image)

	// WRITTEN-BUT-EMPTY is a usage error, whichever flag it is. The check is on
	// sourceSnapshotSet, not on the trimmed value: an empty -source-snapshot
	// would otherwise skip the snapshot branch below and fall through to the
	// default image, launching a sandbox the operator did not ask for.
	if vf.sourceSnapshotSet && snapshotID == "" {
		return daemonclient.CreateRequest{}, createSource{},
			fmt.Errorf("create's -source-snapshot needs a snapshot id; an empty value would "+
				"launch the default image (%s) instead of a snapshot", defaultCreateImage)
	}
	if snapshotID != "" {
		// The mutual exclusion is decided by whether -image was WRITTEN, not by
		// its value: vf.image is seeded with the default, so comparing values
		// would refuse `create -image alpine:3.20 -source-snapshot x` while
		// accepting `create -image "" -source-snapshot x`. imageSet is what the
		// flag package's Visit reports.
		if vf.imageSet {
			return daemonclient.CreateRequest{}, createSource{},
				fmt.Errorf("create takes one source: -image and -source-snapshot %q were both "+
					"given", snapshotID)
		}
		req.Source = &daemonclient.CreateSource{Type: "snapshot", SnapshotID: snapshotID}
		return req, createSource{kind: "source-snapshot", value: snapshotID}, nil
	}
	if vf.imageSet && image == "" {
		// The same mistake on -image: an explicitly empty image names nothing,
		// and the flag's default would otherwise be sent as if unwritten.
		return daemonclient.CreateRequest{}, createSource{},
			fmt.Errorf("create's -image needs an image reference; an empty value names no image")
	}
	if image == "" {
		return daemonclient.CreateRequest{}, createSource{},
			fmt.Errorf("create needs a source: -image IMAGE, or -source-snapshot SNAPSHOT")
	}
	req.Image = image
	return req, createSource{kind: "image", value: image}, nil
}

// defaultCreateImage is create's -image default: the image an unwritten flag
// launches.
const defaultCreateImage = "alpine:3.20"

// --- list ---------------------------------------------------------------------

// listCmd is `aiboxd list`: every sandbox the daemon holds.
//
// THE EMPTY ANSWER goes to stderr and leaves stdout empty, mirroring the
// in-process list's emptyListNote: a bare header reads as a bug, and a script's
// pipeline must stay empty because there is nothing to carry.
func listCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("list", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("list"))
		return exitOK
	}
	sandboxes, err := inv.client.List(context.Background())
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}

	if inv.flags.json {
		if sandboxes == nil {
			sandboxes = []daemonclient.Sandbox{}
		}
		if err := writeJSON(stdout, sandboxes); err != nil {
			return daemonFail(stderr, err)
		}
		return exitOK
	}
	if inv.flags.quiet {
		for _, sb := range sandboxes {
			fmt.Fprintln(stdout, sb.Name)
		}
		if len(sandboxes) == 0 {
			fmt.Fprintln(stderr, emptyDaemonListNote)
		}
		return exitOK
	}
	if len(sandboxes) == 0 {
		fmt.Fprintln(stderr, emptyDaemonListNote)
		return exitOK
	}

	rows := make([][]string, 0, len(sandboxes))
	for _, sb := range sandboxes {
		rows = append(rows, []string{sb.Name, sb.Status, sb.CurrentSessionID})
	}
	fmt.Fprint(stdout, cliui.Table{
		Headers: daemonListHeader,
		Align:   daemonListAlign,
		Rows:    rows,
	}.Render(painterForStdout(stdout)))
	return exitOK
}

// emptyDaemonListNote is what an empty list says instead of nothing.
const emptyDaemonListNote = "no sandboxes"

// daemonListHeader is the human table's column set. SESSION rather than memory or
// image: the session id is what a following `exec` or `stop` addresses, and it is
// the one field an operator cannot derive from the name.
var daemonListHeader = []string{"NAME", "STATUS", "SESSION"}

// daemonListAlign is daemonListHeader's alignment: three text columns, all Left,
// because none of them is numeric.
var daemonListAlign = []cliui.Align{cliui.Left, cliui.Left, cliui.Left}

// --- get ----------------------------------------------------------------------

// getCmd is `aiboxd get NAME`: one sandbox's detail.
func getCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("get", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("get"))
		return exitOK
	}
	if len(inv.args) != 1 {
		return exitFor(stderr, usageErr(errors.New("aiboxd get NAME")))
	}
	name := inv.args[0]
	sb, err := inv.client.Get(context.Background(), name)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := writeJSON(stdout, sb); err != nil {
			return daemonFail(stderr, err)
		}
		return exitOK
	}
	pairs := [][2]string{
		{"NAME", sb.Name},
		{"STATUS", sb.Status},
		{"SESSION", sb.CurrentSessionID},
	}
	// The snapshot rows exist ONLY when the daemon reported them. A sandbox that
	// was never snapshotted has no snapshot, and a row with an empty value there
	// would read as "snapshotted into nothing" — so the block's shape is a
	// function of the record, not a fixed template.
	if sb.CurrentSnapshotID != "" {
		pairs = append(pairs, [2]string{"SNAPSHOT", sb.CurrentSnapshotID})
	}
	pairs = append(pairs, sessionSnapshotPairs(sb.Session)...)
	pairs = append(pairs,
		[2]string{"PERSISTENT", strconv.FormatBool(sb.Persistent)},
		[2]string{"CREATED", strconv.FormatInt(sb.CreatedAt, 10)},
		[2]string{"UPDATED", strconv.FormatInt(sb.UpdatedAt, 10)},
	)
	fmt.Fprint(stdout, cliui.KV{Pairs: pairs}.Render(painterForStdout(stdout)))
	return exitOK
}

// sessionSnapshotPairs is the snapshot-related part of a session's detail, in a
// fixed order, with a row only for a field the wire carried.
//
// The millisecond timestamps are printed as milliseconds, like every other time
// on this wire (CREATED, UPDATED): a formatted date would be a second rendering
// of a value whose whole audience is a script comparing it to the daemon's.
func sessionSnapshotPairs(s daemonclient.SandboxSession) [][2]string {
	return snapshotFieldPairs(s.StopReason, s.StoppedAt, s.SourceSnapshotID, s.SnapshottedAt)
}

// snapshotFieldPairs is the one spelling of those four rows: `get` renders them
// from two different wire types (a session, and the session half of a sandbox
// read), so the labels live here once.
func snapshotFieldPairs(stopReason string, stoppedAt *int64, sourceSnapshotID string, snapshottedAt *int64) [][2]string {
	var pairs [][2]string
	if stopReason != "" {
		pairs = append(pairs, [2]string{"STOP REASON", stopReason})
	}
	if stoppedAt != nil {
		pairs = append(pairs, [2]string{"STOPPED", strconv.FormatInt(*stoppedAt, 10)})
	}
	if sourceSnapshotID != "" {
		pairs = append(pairs, [2]string{"SOURCE SNAPSHOT", sourceSnapshotID})
	}
	if snapshottedAt != nil {
		pairs = append(pairs, [2]string{"SNAPSHOTTED", strconv.FormatInt(*snapshottedAt, 10)})
	}
	return pairs
}

// sessionSnapshotSuffix is the same fields as one line's worth of key=value
// pairs, for the one-line confirmations (stop, start) where a block would bury
// the sentence. Empty for a session that carries none.
func sessionSnapshotSuffix(s daemonclient.Session) string {
	var b strings.Builder
	if s.StopReason != "" {
		fmt.Fprintf(&b, " stop-reason=%s", s.StopReason)
	}
	if s.StoppedAt != nil {
		fmt.Fprintf(&b, " stopped-at=%d", *s.StoppedAt)
	}
	if s.SnapshottedAt != nil {
		fmt.Fprintf(&b, " snapshotted-at=%d", *s.SnapshottedAt)
	}
	if s.SourceSnapshotID != "" {
		fmt.Fprintf(&b, " source-snapshot=%s", s.SourceSnapshotID)
	}
	return b.String()
}

// --- exec ---------------------------------------------------------------------

// execCmd is `aiboxd exec NAME -- CMD [ARG...]`: run a command in the sandbox's
// CURRENT session, streaming its output to this process's.
//
// THE PROCESS STATUS IS THE COMMAND'S, which is why the family's 0/1/2 does not
// describe this verb (execExitStatus). A failure to REACH the command can only be
// told apart by its message, and the message is written to stderr — the same
// trade-off `sandbox exec` makes, for the same reason: a pipeline reads the exit
// code, and remapping the guest's would make `sh -c 'exit 7'` report a status that
// is not the guest's.
func execCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("exec", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("exec"))
		return exitOK
	}
	// -stdin and -json only mean something with -detach: the foreground form
	// streams the command's output and carries no stdin back to the guest, so a
	// bare -stdin or a bare -json is a usage mistake rather than a silent no-op.
	if inv.flags.attachStdin && !inv.flags.detach {
		return exitFor(stderr, usageErr(errors.New(
			"exec -stdin only applies to a detached command; add -detach")))
	}
	if inv.flags.json && !inv.flags.detach {
		return exitFor(stderr, usageErr(errors.New(
			"exec -json only applies to a detached command; add -detach")))
	}
	if len(inv.args) < 2 {
		return exitFor(stderr, usageErr(errors.New("aiboxd exec NAME -- CMD [ARG...]")))
	}
	name, argv := inv.args[0], inv.args[1:]

	if inv.flags.detach {
		return execDetached(inv, name, argv, stdout, stderr)
	}
	return execForeground(inv, name, argv, stdout, stderr)
}

// execDetached is `exec -detach`: start the command and return at once.
//
// STDOUT IS THE COMMAND ID ALONE so `id=$(aiboxd exec -detach sb-1 -- cmd)` works;
// the human `started ...` line goes to stderr, matching `create`.
func execDetached(inv *daemonInvocation, name string, argv []string, stdout, stderr io.Writer) int {
	ctx := context.Background()
	sessionID, err := currentSession(ctx, inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	cmd, err := inv.client.StartDetached(ctx, sessionID, argv, inv.flags.attachStdin)
	if err != nil {
		// A 410 sandbox_stopped is the one refusal this verb answers by
		// resuming — once — and retrying against the new epoch. A resume that
		// is itself refused replaces err with the DAEMON'S refusal, so the
		// operator reads why the sandbox cannot come back rather than the stale
		// 410. See resumeIfStopped for why it is bounded and why only this code.
		if resumedID, ok, rerr := resumeIfStopped(ctx, inv, name, err); rerr != nil {
			err = rerr
		} else if ok {
			sessionID = resumedID
			cmd, err = inv.client.StartDetached(ctx, sessionID, argv, inv.flags.attachStdin)
		}
		if err != nil {
			return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
		}
	}
	if inv.flags.json {
		if err := writeJSON(stdout, cmd); err != nil {
			return daemonFail(stderr, err)
		}
		return exitOK
	}
	fmt.Fprintln(stdout, cmd.ID)
	fmt.Fprintf(stderr, "started %s in %s\n", cmd.ID, name)
	return exitOK
}

// execForeground is `exec NAME -- CMD [ARG...]`: run the command in the sandbox's
// CURRENT session, streaming its output to this process's.
//
// THE PROCESS STATUS IS THE COMMAND'S, which is why the family's 0/1/2 does not
// describe this verb (execExitStatus). A failure to REACH the command can only be
// told apart by its message, and the message is written to stderr — the same
// trade-off `sandbox exec` makes, for the same reason: a pipeline reads the exit
// code, and remapping the guest's would make `sh -c 'exit 7'` report a status that
// is not the guest's.
func execForeground(inv *daemonInvocation, name string, argv []string, stdout, stderr io.Writer) int {
	ctx := context.Background()
	sessionID, err := currentSession(ctx, inv, name)
	if err != nil {
		return daemonFail(stderr, err)
	}
	code, err := inv.client.Exec(ctx, sessionID, argv, stdout, stderr)
	if err != nil {
		// A 410 sandbox_stopped is the one refusal this verb answers by
		// resuming — once — and retrying against the new epoch. The retry is
		// what makes `aiboxd exec` work on a stopped sandbox without the
		// operator first running `aiboxd start`. A resume that is itself
		// refused replaces err with the DAEMON'S refusal (409
		// sandbox_not_resumable and the like), so the operator reads the reason
		// the sandbox cannot come back rather than the stale 410.
		if resumedID, ok, rerr := resumeIfStopped(ctx, inv, name, err); rerr != nil {
			err = rerr
		} else if ok {
			code, err = inv.client.Exec(ctx, resumedID, argv, stdout, stderr)
		}
		if err != nil {
			fmt.Fprintf(stderr, "FAILED: %v\n", withCredentialHint(err, inv.tokenPath))
			// The command may still have run and produced an exit code; the
			// client returns -1 when it could not be learned. Only a real code
			// is passed on.
			if code >= 0 {
				return code
			}
			return exitFail
		}
	}
	return code
}

// resumeIfStopped attempts the ONE automatic resume an exec performs: if err is
// the 410 sandbox_stopped the session routes answer, it resumes the sandbox and
// returns the NEW session id with true. Every other error is not this verb's
// business: the retry is off and the id empty, so the caller reports it as it came.
//
// A REFUSED RESUME IS NOT A NON-EVENT. When the resume ITSELF fails — 409
// sandbox_not_resumable because the stop discarded the disk, 404 for a name that
// went away, 422 for a sandbox still installing — the daemon's own error is
// returned instead of the stale 410, and the command is NOT retried. That is the
// difference an operator acts on: "sandbox_not_resumable" is a fact, while
// "sandbox_stopped: resume it or create a new one" invites the retry the daemon
// has just refused. startCmd reports the same refusal verbatim; exec must not
// tell a different story about the same daemon.
//
// A non-empty id with true means "a new session was minted, retry against it". An
// error means "do not retry, report this" — the two outcomes are distinguished by
// the id, never by `ok`, so a caller that ignored the bool could not retry into a
// session that does not exist.
//
// # Why exactly once, and why only this code
//
// 410 sandbox_stopped is the SDK's withResume signal, and the CLI is the same
// client: an operator typing `aiboxd exec sb-1 -- make` after a stop must not
// have to remember `aiboxd start` first. But a blind retry loops: a client that
// answers 410 with another 410 spins forever. So the retry happens ONCE, and only
// when the signal is exactly this pair:
//
//   - 409 sandbox_not_resumable means the stop discarded the disk; resuming
//     would fail the same way, so the DAEMON'S refusal is reported and the
//     command is not retried.
//   - 409 sandbox_not_ready and 500s are not the daemon saying "resume me".
//   - A resume that ITSELF fails is reported rather than retried.
//
// The retried command then runs against the returned id — the new boot — and a
// second 410 is reported, not resumed again: a daemon that refuses a session it
// just minted has a defect, and looping would hide it as a hang.
func resumeIfStopped(ctx context.Context, inv *daemonInvocation, name string, err error) (string, bool, error) {
	if !errors.Is(err, &daemonclient.Error{Code: daemonclient.CodeSandboxStopped}) {
		return "", false, nil
	}
	sb, _, rerr := inv.client.Resume(ctx, name)
	if rerr != nil {
		// The daemon REFUSED the resume. Its error is what the caller must
		// report: keeping the stale 410 would quote the previous answer to a
		// question the daemon has since answered differently.
		return "", false, rerr
	}
	if sb.CurrentSessionID == "" {
		return "", false, fmt.Errorf("resumed %s but the daemon reported no current "+
			"session, so there is nothing to retry against", name)
	}
	return sb.CurrentSessionID, true, nil
}

// --- start --------------------------------------------------------------------

// startCmd is `aiboxd start NAME`: resume a stopped sandbox on the running
// daemon and print its new session id.
//
// STDOUT IS THE NEW SESSION ID ALONE, matching `create`, so
// `sid=$(aiboxd start sb-1)` works. The human line goes to stderr.
//
// A RESUME OF A RUNNING SANDBOX IS NOT AN ERROR. The daemon answers 200 with
// resumed:false, which is the same idempotence `stop` has: the verb asks for
// "this sandbox is serving" and a running one already is. Exiting 1 there would
// make `aiboxd start` unusable in a script that does not first check the state.
//
// A REFUSAL IS THE DAEMON'S CODE (409 sandbox_not_resumable when the stop
// discarded the disk), reported verbatim: an operator acts on "not resumable",
// not on "start failed".
func startCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("start", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("start"))
		return exitOK
	}
	if len(inv.args) != 1 {
		return exitFor(stderr, usageErr(errors.New("aiboxd start NAME")))
	}
	name := inv.args[0]

	sb, resumed, err := inv.client.Resume(context.Background(), name)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := writeJSON(stdout, sb); err != nil {
			return daemonFail(stderr, err)
		}
		return exitOK
	}
	fmt.Fprintln(stdout, sb.CurrentSessionID)
	if resumed {
		fmt.Fprintf(stderr, "resumed %s as %s\n", name, sb.CurrentSessionID)
	} else {
		fmt.Fprintf(stderr, "%s is already running as %s\n", name, sb.CurrentSessionID)
	}
	return exitOK
}

// --- stop ---------------------------------------------------------------------

// stopCmd is `aiboxd stop NAME`: stop the sandbox's current session.
//
// STDOUT IS EMPTY in the human path — a stop is state a script re-runs, and the id
// it already knows is not data. `stopped ...` is confirmation for the person and
// goes to stderr.
func stopCmd(args []string, stdout, stderr io.Writer) int {
	inv, err := newDaemonInvocation("stop", args)
	if err != nil {
		return daemonFail(stderr, err)
	}
	if inv.flags.help {
		fmt.Fprint(stdout, daemonVerbUsage("stop"))
		return exitOK
	}
	if len(inv.args) != 1 {
		return exitFor(stderr, usageErr(errors.New("aiboxd stop NAME")))
	}
	name := inv.args[0]

	sb, err := inv.client.Get(context.Background(), name)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if sb.CurrentSessionID == "" {
		return daemonFail(stderr, fmt.Errorf("sandbox %s has no current session, so there is "+
			"nothing to stop", name))
	}
	sess, err := inv.client.StopResult(context.Background(), sb.CurrentSessionID)
	if err != nil {
		return daemonFail(stderr, withCredentialHint(err, inv.tokenPath))
	}
	if inv.flags.json {
		if err := writeJSON(stdout, sess.Session); err != nil {
			return daemonFail(stderr, err)
		}
		return exitOK
	}
	fmt.Fprintf(stderr, "stopped %s: session=%s status=%s%s\n", name, sess.Session.ID,
		sess.Session.Status, sessionSnapshotSuffix(sess.Session))
	return exitOK
}

// --- dispatch -----------------------------------------------------------------

// daemonFail prints err the stack's way and returns the exit code: 2 when the
// COMMAND LINE was wrong, 1 when the command ran and failed.
//
// A *daemonclient.Error prints as `code: message` through its own Error(), so a
// refusal names the daemon's code rather than the HTTP status: `sandbox_not_found:
// ...` is something an operator can act on, `400 Bad Request` is not.
func daemonFail(stderr io.Writer, err error) int {
	return exitFor(stderr, err)
}

// execExitStatus is `exec`'s EXIT STATUS block: the command's own status, passed
// through, plus the one number this side reserves, plus what -detach changes.
//
// It REPLACES the family's three lines rather than extending them, because a page
// printing "1 the command failed" beside a pass-through 0-255 would quote a rule
// the verb does not follow.
//
// The -detach row is separate because it is a different MEANING of exit 0: with
// -detach the verb returns as soon as the command starts, so 0 says "started",
// not "succeeded" — the command's own status is never awaited (See execDetached).
var execExitStatus = []string{
	"  0-255  the command's own exit status, passed through unchanged",
	"  1      aiboxd failed before the command could run; the reason is on stderr",
	"  0      with -detach, the command started; its status is not awaited",
}
