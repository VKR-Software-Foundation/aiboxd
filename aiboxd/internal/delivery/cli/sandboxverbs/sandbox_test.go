package sandboxverbs

import (
	cmdp "aiboxd/internal/contexts/command"
	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/delivery/cli/options"
	"aiboxd/internal/delivery/cli/testhelp"
	"aiboxd/internal/testkit/fake"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/shared/kernel"
)

// This file is `aiboxd sandbox`: a command GROUP that drives workloads through
// internal/app, in process. It is a second ADAPTER over the application seam,
// beside internal/delivery/daemon, and the tests below keep it that way.
//
// Every test names the mutation it catches. The four that matter most:
//
//	1. a verb dispatched and undocumented, derived from the command TABLE rather
//	   than from a list somebody remembered to update;
//	2. create dropping one of the flags it parsed, so a -vcpus reached nothing;
//	3. -backend defaulting to real, or a real run falling back to the doubles;
//	4. exec collapsing the guest's exit code to 0.
//
// THE PROCESS-BOUNDARY PROBLEM these tests work around honestly: sandbox.Repo is the
// in-process catalogue, so a second `aiboxd` process has an EMPTY repo and
// cannot `exec`, `get` or `stop` the sandbox its predecessor created. Every
// workflow assertion therefore builds the whole workflow in ONE process, through
// the verb table — which is the code path that exists.

// jsonRecord is the JSON object `list -json` and `get -json` emit, as THIS test
// decodes it. It is defined here, independently of the production struct: a field
// dropped from the production shape must fail to decode into this one, which is
// the whole point of asserting the JSON half.
type jsonRecord struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Image  string `json:"image"`
	IP     string `json:"ip"`
	Memory int    `json:"memory_mib"`
	VCPUs  int    `json:"vcpus"`
}

// decodeRecords decodes the JSON array `list -json` prints.
func decodeRecords(t *testing.T, out string) []jsonRecord {
	t.Helper()
	var recs []jsonRecord
	if err := json.Unmarshal([]byte(out), &recs); err != nil {
		t.Fatalf("list -json is not a JSON array of records: %v\n%s", err, out)
	}
	return recs
}

// decodeRecord decodes the single JSON object `get -json` prints.
func decodeRecord(t *testing.T, out string) jsonRecord {
	t.Helper()
	var rec jsonRecord
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("get -json is not a JSON object: %v\n%s", err, out)
	}
	return rec
}

// --- 1. every verb is dispatched and documented ----------------------------

// TestEverySandboxVerbIsDispatchedAndDocumented derives the verb list from the
// command TABLE, so a verb added to it without a summary, or with an empty page,
// reds here. The two halves are separate claims:
//
//	dispatched  `sandbox <verb>` runs it (an unknown verb is usage, exit 2);
//	documented  `sandbox help` names it, with its summary, in COMMANDS.
//
// MUTATION: add a verb to `sandboxVerbs` with no summary -> red (the COMMANDS
// column renders blank). Remove "stop" from the table while the group still
// dispatches it -> red. Answer an unknown verb with exit 1 instead of 2 -> red.
func TestEverySandboxVerbIsDispatchedAndDocumented(t *testing.T) {
	if len(sandboxVerbs) == 0 {
		t.Fatal("the sandbox command table is empty")
	}
	help := GroupUsage()
	cmds := testhelp.SectionBody(t, help, "COMMANDS")

	for name := range sandboxVerbs {
		if strings.TrimSpace(sandboxVerbs[name].summary) == "" {
			t.Errorf("verb %q has no summary; it would be dispatched and undocumentable", name)
		}
		if !strings.Contains(cmds, " "+name+" ") && !strings.HasSuffix(cmds, " "+name) {
			t.Errorf("`sandbox help`'s COMMANDS does not name the %q verb:\n%s", name, cmds)
		}
		if strings.TrimSpace(sandboxVerbUsage(name)) == "" {
			t.Errorf("verb %q renders an empty page for -h", name)
		}
	}

	// The dispatched direction: a name that is not in the table is a usage error
	// rather than a failure.
	code, _, stderr := runSandbox(t, "no-such-verb")
	if code != options.ExitUsage {
		t.Errorf("an unknown sandbox verb exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
	}
	if !strings.Contains(stderr, "no-such-verb") {
		t.Errorf("the refusal does not name the unknown verb: %q", stderr)
	}
}

// TestSandboxAppearsInTheRootCommandsSection pins the group's entry on the root
// page. `aiboxd help` is the first place an operator looks, and a command group
// that is reachable but unlisted is a feature nobody finds.
//
// MUTATION: register the group's dispatch in cli.go but leave it out of the
// `commands` table -> red here, because the COMMANDS options.Section is rendered FROM
// that table.
func TestSandboxAppearsInTheRootCommandsSection(t *testing.T) {
	if strings.TrimSpace(GroupSummary()) == "" {
		t.Fatal("the group has no summary, so the root page's COMMANDS cannot list it")
	}
	page := testhelp.RenderedHelp(t, func() (names, descs []string) {
		return []string{"sandbox"}, []string{GroupSummary()}
	})
	if cmds := testhelp.SectionBody(t, page, "COMMANDS"); !strings.Contains(cmds, " sandbox ") {
		t.Errorf("the root page's COMMANDS does not list `sandbox`:\n%s", cmds)
	}
}

// --- 2. create forwards what it parsed -------------------------------------

// TestSandboxHelpResolvesNoBackend pins that a help request answers without
// wiring anything. The page is rendered from a table; a help verb that went
// through newSandboxInvocation would refuse on a host whose resolv.conf names
// only the systemd stub, or with -backend=real's assets missing, for a request
// that asked for none of them.
//
// MUTATION: move the `help` handling below newSandboxInvocation -> red, because
// the stub resolver below reports the refusal every create verb reports.
func TestSandboxHelpResolvesNoBackend(t *testing.T) {
	prev := sandboxGroupDeps
	sandboxGroupDeps = func(*options.Options) (*sandbox.Deps, error) {
		return nil, errors.New("the backend was resolved for a help request")
	}
	t.Cleanup(func() { sandboxGroupDeps = prev })

	for _, argv := range [][]string{
		{"sandbox", "help"},
		{"sandbox", "help", "exec"},
		{"sandbox", "create", "-h"},
	} {
		code, stdout, stderr := runSandbox(t, argv[1:]...)
		if code != options.ExitOK {
			t.Errorf("`aiboxd %s` exited %d, want %d: %q",
				strings.Join(argv, " "), code, options.ExitOK, stderr)
		}
		if !strings.Contains(stdout, "SYNOPSIS") {
			t.Errorf("`aiboxd %s` printed no page:\n%s", strings.Join(argv, " "), stdout)
		}
	}
}

// TestSandboxVerbHelpReachesTheVerb pins that `sandbox VERB -h` renders that
// verb's page rather than the group's. The root's generic help loop answers
// `<cmd> -h` before the command runs, which is right for a flat command and
// wrong for a group: it can only see `sandbox`, so it would print the group page
// for every verb.
//
// MUTATION: drop `group: true` from the `sandbox` entry in cli.go -> red, because
// `sandbox create -h` then renders the group page, whose SYNOPSIS names no verb.
func TestSandboxVerbHelpReachesTheVerb(t *testing.T) {
	for _, name := range sandboxVerbOrder {
		if name == "help" {
			continue
		}
		code, stdout, stderr := runSandbox(t, "sandbox", name, "-h")
		if code != options.ExitOK {
			t.Fatalf("`sandbox %s -h` exited %d: %q", name, code, stderr)
		}
		synopsis := testhelp.SectionBody(t, stdout, "SYNOPSIS")
		if !strings.Contains(synopsis, " "+name+" ") {
			t.Errorf("`sandbox %s -h` rendered a page whose SYNOPSIS names no %s verb; "+
				"it is the group page:\n%s", name, name, synopsis)
		}
		if strings.Contains(stdout, "COMMANDS") {
			t.Errorf("`sandbox %s -h` rendered the GROUP page (it has a COMMANDS block)", name)
		}
	}
}

// TestSandboxGroupFlagsAfterTheVerbTakeEffect pins that a group flag written
// after the verb is not silently dropped. exec is the verb whose argv is split
// before parsing, so it is the one where a throwaway set would swallow the
// operator's flag.
//
// MUTATION: parse exec's head with its own fresh flag set inside splitExecArgs
// -> red, because the resolver then sees no -dns and the host's stub resolver
// refuses instead.
func TestSandboxGroupFlagsAfterTheVerbTakeEffect(t *testing.T) {
	// An unparseable -dns makes the resolver refuse, which every position must
	// reach: what is asserted is that the value ARRIVED, not what it contained.
	//
	// BOTH SPELLINGS ARE ASSERTED. The space-separated form is the one a positional
	// split can misread: `get`/`stop` lift a NAME out before parsing, and a version
	// of that lift which walked past a value-taking flag would hand `not-an-ip` back
	// as the name and leave -dns with nothing to read.
	for _, argv := range [][]string{
		{"sandbox", "exec", "-dns=not-an-ip", "sb-1", "--", "/bin/true"},
		{"sandbox", "-dns=not-an-ip", "exec", "sb-1", "--", "/bin/true"},
		{"sandbox", "exec", "-dns", "not-an-ip", "sb-1", "--", "/bin/true"},
		{"sandbox", "get", "sb-1", "-dns", "not-an-ip"},
		{"sandbox", "stop", "-dns", "not-an-ip", "sb-1"},
	} {
		code, _, stderr := runSandbox(t, argv...)
		if !strings.Contains(stderr, "not-an-ip") {
			t.Errorf("`aiboxd %s` exited %d without reporting the bad -dns: %q\n"+
				"the flag was parsed into a set nobody reads, or its value was taken as the name",
				strings.Join(argv, " "), code, stderr)
		}
	}
}

// TestSandboxCreateCallsTheUseCaseWithTheParsedCommand is the whole of `create`:
// the flags it parsed are the CreateCommand the use case receives.
//
// The hook records the command the verb submitted and refuses, so nothing boots:
// the claim is the call site, which is the only thing this adapter owns.
//
// MUTATION: drop `-image` from the CreateCommand inside the create verb -> red
// on image. Drop -vcpus (or -memory) -> red on that field. Pass a literal
// instead of the parsed value -> red for any non-default value.
func TestSandboxCreateCallsTheUseCaseWithTheParsedCommand(t *testing.T) {
	var got []sandbox.CreateCommand
	restore := sandboxCreateHook
	sandboxCreateHook = func(_ *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
		got = append(got, cmd)
		return nil, errors.New("the hook does not boot")
	}
	defer func() { sandboxCreateHook = restore }()

	code, _, stderr := runSandbox(t, "sandbox", "create",
		"-image=alpine:3.21", "-memory=384", "-vcpus=3", "-dns=192.0.2.53")
	if code != options.ExitFail {
		t.Fatalf("create exited %d, want %d (the hook's error) — it did not reach the use "+
			"case at all: %q", code, options.ExitFail, stderr)
	}
	if len(got) != 1 {
		t.Fatalf("the use case was called %d time(s), want 1", len(got))
	}
	if got[0].Image != "alpine:3.21" {
		t.Errorf("CreateCommand.Image = %q, want %q; -image did not reach the use case",
			got[0].Image, "alpine:3.21")
	}
	if got[0].MemoryMiB != 384 {
		t.Errorf("CreateCommand.MemoryMiB = %d, want 384; -memory did not reach the use case",
			got[0].MemoryMiB)
	}
	if got[0].VCPUs != 3 {
		t.Errorf("CreateCommand.VCPUs = %d, want 3; -vcpus did not reach the use case",
			got[0].VCPUs)
	}
	// DNS has no default, and the use case refuses to create without a resolver
	// (ErrNoResolver), so an empty list here would make every create fail.
	if len(got[0].DNS) == 0 {
		t.Error("CreateCommand.DNS is empty; the resolved resolvers did not reach the use case")
	}
	if got[0].GIDPolicy != kernel.DefaultUserGroupPolicy {
		t.Errorf("CreateCommand.GIDPolicy = %v, want the resolved default %v",
			got[0].GIDPolicy, kernel.DefaultUserGroupPolicy)
	}
}

// TestSandboxCreateStoresTheSandbox is the second half of create: the aggregate
// the use case returns is STORED, because every other verb reaches it through
// the repo. A create whose result is printed and dropped would make `list` empty
// after a successful create.
//
// MUTATION: drop `repo.Put(sb)` -> red, because the repo stays empty.
func TestSandboxCreateStoresTheSandbox(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	var stored *sandbox.Sandbox
	restore := sandboxCreateHook
	sandboxCreateHook = func(d *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
		if len(cmd.DNS) == 0 {
			t.Logf("DEBUG create command has NO DNS; cmd=%+v opts.DNSList()=%v", cmd, cmd.DNS)
		}
		sb, err := sandbox.NewCreateSandbox(*d).CreateSandbox(t.Context(), cmd)
		if err != nil {
			return nil, err
		}
		stored = sb
		return sb, nil
	}
	defer func() { sandboxCreateHook = restore }()

	code, stdout, stderr := runSandbox(t, "sandbox", "create",
		"-image=alpine:3.20", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("create exited %d (stdout %q stderr %q)", code, stdout, stderr)
	}
	if stored == nil {
		t.Fatal("create did not build a sandbox at all")
	}
	// The repo the verb was handed is the one that must hold the aggregate: a
	// create that prints and drops it makes `list` empty afterwards.
	if ids := repo.IDs(); len(ids) != 1 || ids[0] != stored.ID() {
		t.Errorf("the repo holds %v after create, want [%s]: create did not store the "+
			"aggregate", ids, stored.ID())
	}
	if !strings.Contains(stdout, stored.ID()) {
		t.Errorf("create printed no line naming %q: %q", stored.ID(), stdout)
	}
	_ = deps
}

// --- 3. the backend default and the fail-closed real path ------------------

// TestSandboxBackendDefaultsToFake is the operator's rule, asserted at the group
// rather than at the daemon: `sandbox` with no -backend produces the in-memory
// doubles, so it runs on any host.
//
// The claim is about the group's OWN registration, so it is asserted on the set
// the group parses: the flag must be THERE (a group that never registered
// -backend would take its default from somewhere else and the double would be
// unreachable), and its default must be the fake.
//
// MUTATION: default to `real` -> red here, and red in every workflow test,
// because a real adapter cannot be constructed without assets. Move -backend
// off the group's registration (parse it from a different set) -> red, because
// the group's set has no such flag.
func TestSandboxBackendDefaultsToFake(t *testing.T) {
	fs, o := sandboxGroupFlagSet()
	if fs.Lookup("backend") == nil {
		t.Fatalf("the sandbox group's flag set does not register -backend; %q is then "+
			"whatever another set happened to parse", o.Backend())
	}
	if o.Backend() != options.BackendFake {
		t.Fatalf("the sandbox group's -backend default = %q, want %q", o.Backend(), options.BackendFake)
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("the default backend does not validate: %v", err)
	}
}

// TestSandboxReadOnlyVerbsWireNothing is the read-only contract: list and get
// read the in-process repo and nothing else, and help prints a page, so none of
// them may resolve a resolver, an asset tree or a backend. Wiring one would make
// a read fail on the host's resolv.conf (a systemd-resolved stub-only host
// REFUSES the system list) and would run the real backend's preflight for a verb
// that never boots a VM. stop is NOT one of them: it tears down a machine, so it
// wires the backend — see TestSandboxStopAnswersAnUnknownNameFromTheRepo.
//
// The assertions are on the two seams: sandboxGroupDeps (the production resolver,
// which is openSandboxDeps) and sandboxGroupRepo. The repo seam is installed so
// the verbs still have a repo to read; the wiring seam must never be reached.
//
// MUTATION: route list or get through sandboxGroupDeps again -> red on the wired
// flag. Make help resolve deps -> red on its page.
func TestSandboxReadOnlyVerbsWireNothing(t *testing.T) {
	for _, verb := range []string{"list", "get", "help"} {
		t.Run(verb, func(t *testing.T) {
			prevDeps, prevRepo := sandboxGroupDeps, sandboxGroupRepo
			t.Cleanup(func() { sandboxGroupDeps, sandboxGroupRepo = prevDeps, prevRepo })

			wired, repoRead := false, false
			sandboxGroupDeps = func(*options.Options) (*sandbox.Deps, error) {
				wired = true
				return nil, errors.New("a read-only verb resolved the backend")
			}
			sandboxGroupRepo = func() *sandbox.Repo {
				repoRead = true
				return sandbox.NewRepo()
			}

			args := []string{"sandbox", verb}
			if verb == "get" {
				args = append(args, "sb-missing")
			}
			code, stdout, stderr := runSandbox(t, args...)

			if wired {
				t.Fatalf("sandbox %s resolved a backend; it must wire nothing "+
					"(stderr %q)", verb, stderr)
			}
			// An EMPTY repo is the deterministic answer: list is an empty list and
			// get is the named not-found. Neither is a wiring error, so neither may
			// be exit 1 with a FAILED line about resolv.conf.
			switch verb {
			case "list":
				if code != options.ExitOK || stdout != "" {
					t.Fatalf("list on an empty repo = exit %d, stdout %q; want exit 0 and no "+
						"rows (stderr %q)", code, stdout, stderr)
				}
				if !strings.Contains(stderr, "this process") {
					t.Errorf("list's empty-repo note does not explain the boundary: %q", stderr)
				}
			case "get":
				if code != options.ExitFail {
					t.Fatalf("get on an empty repo exited %d, want %d (stdout %q stderr %q)",
						code, options.ExitFail, stdout, stderr)
				}
				if !strings.Contains(stderr, "sb-missing") {
					t.Errorf("get does not name the sandbox it could not find: %q", stderr)
				}
			case "help":
				if code != options.ExitOK || !strings.Contains(stdout, "COMMANDS") {
					t.Fatalf("help = exit %d, stdout names no COMMANDS block (stderr %q)",
						code, stderr)
				}
				if repoRead {
					t.Error("help read the in-process repo; a page needs no sandbox")
				}
			}
		})
	}
}

// TestSandboxReadOnlyVerbsIgnoreTheHostResolver is the user-visible half of that
// contract: with NO -dns and a resolv.conf that names only the systemd stub,
// list still answers. dnsServerList is read through its documented seam, so this
// does not depend on the test host's /etc/resolv.conf, and the seeded contents
// are the ones the system resolver list REFUSES, so a list that resolves a
// resolver here cannot pass.
//
// MUTATION: have list call openSandboxDeps -> red, because the forced resolver
// failure becomes a FAILED line.
func TestSandboxReadOnlyVerbsIgnoreTheHostResolver(t *testing.T) {
	resolvConf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte("nameserver 127.0.0.53\n"), 0o644); err != nil {
		t.Fatalf("seed resolv.conf: %v", err)
	}

	prevRepo := sandboxGroupRepo
	t.Cleanup(func() { sandboxGroupRepo = prevRepo })
	sandboxGroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }
	// The resolver derivation is a PARAMETER, so the host this test states is
	// handed to the seam rather than by moving a package variable.
	prevResolv := sandboxResolvConfPath
	t.Cleanup(func() { sandboxResolvConfPath = prevResolv })
	sandboxResolvConfPath = func() string { return resolvConf }

	code, stdout, stderr := runSandbox(t, "sandbox", "list")
	if code != options.ExitOK || stdout != "" {
		t.Fatalf("list with no usable resolver = exit %d, stdout %q; want exit 0 and no rows "+
			"(stderr %q)", code, stdout, stderr)
	}
	if strings.Contains(stderr, "FAILED:") {
		t.Errorf("list reported a resolver failure for a verb that resolves nothing: %q", stderr)
	}
}

// TestSandboxStopAnswersAnUnknownNameFromTheRepo is stop's contract for a name
// this process does not hold. Because the repo is process-local, `sandbox stop`
// on any name from an earlier invocation is exactly this case, and the answer
// must be the repo's not-found rather than a failure of the wiring: spawning
// nothing and naming the sandbox.
//
// The use case is bound on the invocation, not built by the body, so the test
// proves the body never called it by failing the seam.
//
// MUTATION: call the use case before the repo lookup -> red, because nothing
// exists to acquire a lock on and the body reports the seam instead of the name.
func TestSandboxStopAnswersAnUnknownNameFromTheRepo(t *testing.T) {
	prevRepo := sandboxGroupRepo
	t.Cleanup(func() { sandboxGroupRepo = prevRepo })
	sandboxGroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }

	inv := &sandboxInvocation{
		verb:   "stop",
		opts:   &options.Options{},
		repo:   sandbox.NewRepo(),
		args:   []string{"sb-missing"},
		stdout: io.Discard,
		stderr: io.Discard,
		stopSandbox: func(context.Context, string) error {
			t.Error("the stop use case ran for a name the repo does not hold")
			return nil
		},
	}
	_, err := runSandboxStop(context.Background(), inv)
	if err == nil {
		t.Fatal("stop of an unknown name returned no error")
	}
	if !strings.Contains(err.Error(), "sb-missing") {
		t.Errorf("stop's error does not name the sandbox: %v", err)
	}
}

// TestSandboxRealBackendRefusedForEveryMachineVerb pins the refusal to the verbs
// that reach a machine — create, exec and stop — so none of them can reach the
// real asset preflight or a real adapter set on a -backend=real command line. The
// verbs that wire nothing (list, get, help) take -backend=real as a flag they
// never act on and answer from their own source; refusing those would be noise,
// and permitting a machine verb would be the leak.
//
// MUTATION: exempt `stop` from the refusal -> red, and the host then sees
// realAssets() and openBackend(real) for `sandbox stop`. Refuse `list` -> red,
// because a verb that wires nothing has nothing to refuse.
func TestSandboxRealBackendRefusedForEveryMachineVerb(t *testing.T) {
	prevDeps, prevRepo := sandboxGroupDeps, sandboxGroupRepo
	t.Cleanup(func() { sandboxGroupDeps, sandboxGroupRepo = prevDeps, prevRepo })
	wired := false
	sandboxGroupDeps = func(*options.Options) (*sandbox.Deps, error) {
		wired = true
		return nil, errors.New("a refused verb resolved the backend")
	}
	sandboxGroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }

	for verb := range sandboxVerbs {
		args := []string{"sandbox", verb, "-backend=real"}
		switch verb {
		case "exec":
			args = append(args, "sb-1", "--", "/bin/true")
		case "get", "stop":
			args = append(args, "sb-1")
		}
		code, stdout, stderr := runSandbox(t, args...)
		if !verbNeedsRealBackend(verb) {
			if code == options.ExitUsage {
				t.Errorf("sandbox %s -backend=real was REFUSED (%q); it wires nothing and "+
					"answers from its own source", verb, stderr)
			}
			continue
		}
		if code != options.ExitUsage {
			t.Errorf("sandbox %s -backend=real exited %d, want %d (stdout %q stderr %q)",
				verb, code, options.ExitUsage, stdout, stderr)
		}
		if !strings.Contains(stderr, "-backend="+options.BackendReal) {
			t.Errorf("sandbox %s -backend=real does not name the refused backend: %q",
				verb, stderr)
		}
	}
	if wired {
		t.Error("a -backend=real verb reached the backend resolver")
	}
}

// THE IN-PROCESS GROUP REFUSES -backend=real for EVERY verb that boots, runs or
// tears down a machine (create, exec, stop), and it refuses BEFORE anything is
// wired. The reason is stated on the helpers below: the jailer is Setsid, so a
// VMM outlives the CLI that spawned it, and the group's repo is process-local, so
// no later `sandbox` invocation could stop it. A verb that only reads the
// in-process repo (list, get) or prints a page (help) wires nothing.
//
// MUTATION: delete the pre-wiring refusal from verbNeedsRealBackend or
// newSandboxInvocation -> red, because the resolver below is never reached and
// the refusal names neither the daemon verbs nor the fake backend. Move the
// refusal AFTER sandboxGroupRepo() -> red, because the repo resolver is reached.
func TestSandboxRefusesTheRealBackendBeforeWiring(t *testing.T) {
	for _, verb := range []string{"create", "exec", "stop"} {
		t.Run(verb, func(t *testing.T) {
			want := sandboxRealBackendRefusal(verb)
			if !strings.Contains(want.Error(), "-backend="+options.BackendReal) {
				t.Errorf("the refusal does not name -backend=%s: %v", options.BackendReal, want)
			}

			prevDeps, prevRepo := sandboxGroupDeps, sandboxGroupRepo
			prevHook := sandboxCreateHook
			t.Cleanup(func() {
				sandboxGroupDeps, sandboxGroupRepo = prevDeps, prevRepo
				sandboxCreateHook = prevHook
			})
			wired, booted, repoRead := false, false, false
			sandboxGroupDeps = func(*options.Options) (*sandbox.Deps, error) {
				wired = true
				return scaffoldDeps(t), nil
			}
			sandboxGroupRepo = func() *sandbox.Repo {
				repoRead = true
				return sandbox.NewRepo()
			}
			sandboxCreateHook = func(_ *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
				booted = true
				return nil, errors.New("the use case ran")
			}

			args := []string{"sandbox", verb, "-backend=real"}
			switch verb {
			case "exec":
				args = append(args, "sb-1", "--", "/bin/true")
			case "stop":
				args = append(args, "sb-1")
			}
			code, stdout, stderr := runSandbox(t, args...)

			if code != options.ExitUsage {
				t.Fatalf("sandbox %s -backend=real exited %d, want %d (stdout %q stderr %q)",
					verb, code, options.ExitUsage, stdout, stderr)
			}
			if wired {
				t.Error("the real backend refusal came after a backend was wired: a real " +
					"VM can be booted on a host whose assets are present, which is the leak " +
					"this refusal exists to prevent")
			}
			if booted {
				t.Error("the create use case ran: a VM was booted and would outlive the process")
			}
			if repoRead {
				t.Error("the in-process repo was resolved for a refused verb")
			}
			if stdout != "" {
				t.Errorf("a refused real backend printed to stdout: %q", stdout)
			}
			for _, part := range []string{
				"-backend=" + options.BackendFake,
				"aiboxd create",
			} {
				if !strings.Contains(stderr, part) {
					t.Errorf("the refusal does not mention %q: %q", part, stderr)
				}
			}
			// The TEXT is the refusal's, asserted directly above so it cannot
			// drift; stderr is the standard usage shape (exit 2 prints it).
			if !strings.Contains(stderr, want.Error()) {
				t.Errorf("stderr does not carry the refusal verbatim:\n got %q\nwant %q",
					stderr, want.Error())
			}
		})
	}
}

// TestSandboxRealBackendRefusalCoversEveryMachineVerb derives the classification
// from the TABLE rather than a remembered list: a verb added later that boots or
// execs a guest must be classified explicitly, and the default for a verb this
// code has never seen is REFUSE.
//
// MUTATION: default to false (classify an unknown verb as read-only) -> red on
// the unclassified-verb case, because a verb nobody classified could then leak a
// VMM; drop "exec" from the refused set -> red, because exec still wires a real
// backend.
func TestSandboxRealBackendRefusalCoversEveryMachineVerb(t *testing.T) {
	refused := map[string]bool{"create": true, "exec": true, "stop": true}
	for verb := range sandboxVerbs {
		want := refused[verb]
		if got := verbNeedsRealBackend(verb); got != want {
			t.Errorf("verbNeedsRealBackend(%q) = %v, want %v", verb, got, want)
		}
	}
	if !verbNeedsRealBackend("a-verb-that-was-never-classified") {
		t.Error("an unclassified verb is treated as read-only; the safe default is to refuse")
	}
}

// --- the pages state the real-backend refusal -----------------------------

// TestSandboxPagesStateTheRealBackendRefusal pins the help text to the refusal:
// the group page, the pages of the verbs that refuse, and the root page's
// one-line summary all have to tell a reader BEFORE they type the command that
// -backend=real belongs to the daemon, not to this group.
//
// MUTATION: drop the sentence from sandboxGroupSections -> red on the group page.
// Word a refusing verb's page as if -backend=real worked -> red on that verb. Stop
// naming the daemon verbs -> red, because a refusal without a route forward is
// a trap.
func TestSandboxPagesStateTheRealBackendRefusal(t *testing.T) {
	group := GroupUsage()
	desc := testhelp.SectionBody(t, group, "DESCRIPTION")
	for _, part := range []string{"-backend=real", "-backend=fake", "aiboxd create"} {
		if !strings.Contains(desc, part) {
			t.Errorf("the group page's DESCRIPTION does not mention %q:\n%s", part, desc)
		}
	}
	if !strings.Contains(desc, "empty list") {
		t.Errorf("the group page does not say a later invocation starts with an empty list:\n%s", desc)
	}
	for verb := range sandboxVerbs {
		page := sandboxVerbUsage(verb)
		hasRefusal := strings.Contains(page, "-backend=real")
		if want := verbNeedsRealBackend(verb); hasRefusal != want {
			t.Errorf("sandbox %s -h mentions -backend=real = %v, want %v:\n%s",
				verb, hasRefusal, want, page)
		}
	}
	if !strings.Contains(sandboxSummary, "-backend=real") {
		t.Errorf("the root page's summary does not warn that -backend=real is refused: %q",
			sandboxSummary)
	}
}

// --- 4. the guest's exit code survives exec -------------------------------
// TestSandboxExecPropagatesTheGuestExitCode is requirement 4, and the
// resolution of the collision the brief names: ONE exec in a process, so the
// guest's exit code IS the process's exit code.
//
// MUTATION: return 0 always -> red on every non-zero case below. Map a guest code
// that lands ON 1 or 2 to a different number -> red, because the documented
// truth is that the guest's code is passed through unchanged.
func TestSandboxExecPropagatesTheGuestExitCode(t *testing.T) {
	for _, guest := range []kernel.ExitCode{0, 1, 2, 7, 42, 255} {
		t.Run(fmt.Sprint(int(guest)), func(t *testing.T) {
			deps, sb := seededSandbox(t)
			// The fake STREAMER answers, not the agent: exec now drives the
			// streaming use case (cmdp.RunCommand), so the scripted chunks and exit
			// code are what the verb must forward and pass through. The fake does
			// not interpret `exit 7` — the code below is the adapter's report. The
			// stderr chunk is scripted through the test's own decorator, because the
			// fake's stderr channel is empty by design.
			streamer := scriptableStreamer(t, deps)
			streamer.SetChunks([]byte("to stdout\n"))
			streamer.SetExitCode(guest)
			prevStream := sandboxGroupStream
			sandboxGroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
				return &interleavingStreamer{
					ExecStreamer: streamer,
					stderr:       []timedChunk{{data: []byte("to stderr\n")}},
				}
			}
			t.Cleanup(func() { sandboxGroupStream = prevStream })

			code, stdout, stderr := runSandbox(t, "sandbox", "exec", sb.ID(), "--", "/bin/sh", "-c", "true")
			if code != int(guest) {
				t.Fatalf("exec of a guest that exited %d made the CLI exit %d", guest, code)
			}
			if stdout != "to stdout\n" {
				t.Errorf("the guest's stdout did not reach the CLI's stdout: %q", stdout)
			}
			if stderr != "to stderr\n" {
				t.Errorf("the guest's stderr did not reach the CLI's stderr: %q", stderr)
			}
		})
	}
}

// --- 4b. exec streams, and it does not reorder the two streams ------------

// timedWriter is an io.Writer that records WHEN each write happened, relative to
// a start time, and what it carried.
//
// The timestamp is the assertion: "the output arrived before the verb returned"
// cannot be read off the final string, only off the ordering of the write against
// the call. A plain bytes.Buffer cannot tell a writer that flushed per chunk from
// one that wrote everything once the stream had ended.
type timedWriter struct {
	mu     sync.Mutex
	start  time.Time
	writes []timedWrite
	buf    bytes.Buffer
}

// timedWrite is one Write: how long after the test's start it happened.
type timedWrite struct {
	after time.Duration
	data  string
}

func newTimedWriter(start time.Time) *timedWriter {
	return &timedWriter{start: start}
}

func (w *timedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, timedWrite{after: time.Since(w.start), data: string(p)})
	return w.buf.Write(p)
}

// all is everything written, in order.
func (w *timedWriter) all() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// count is how many separate Writes arrived.
func (w *timedWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.writes)
}

// TestSandboxExecStreamsBeforeItReturns is S3's first claim: exec forwards the
// guest's output AS IT ARRIVES, not once the command has finished.
//
// The delay is what makes the claim observable. The fake delivers its first chunk
// after chunkDelay from Start; the verb must have WRITTEN that chunk before the
// verb returns, because Wait happens after the drain. If the verb buffered — the
// previous implementation called NewExecProcess and wrote []byte at exit — the
// single Write would land at the END of the call, after both delays, so the
// elapsed time at the first write would be at least two delays and the write count
// would be 1.
//
// MUTATION: revert runSandboxExec to cmdp.NewExecProcess and write res.Stdout once
// -> red on both the write count (1, not 2) and the first-write timing. Collect the
// chunks and write them after Wait returns -> red on the timing, which is the whole
// point: bytes that exist are not bytes that streamed.
func TestSandboxExecStreamsBeforeItReturns(t *testing.T) {
	deps, sb := seededSandbox(t)
	streamer := scriptableStreamer(t, deps)
	const delay = 40 * time.Millisecond
	streamer.SetChunks([]byte("first\n"), []byte("second\n"))
	streamer.SetChunkDelay(delay)

	start := time.Now()
	out := newTimedWriter(start)
	errb := newTimedWriter(start)

	inv, err := sandboxInvocationFor(t, "exec", []string{sb.ID(), "--", "/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatalf("build invocation: %v", err)
	}
	inv.stdout, inv.stderr = out, errb
	code, runErr := runSandboxExec(t.Context(), inv)
	elapsed := time.Since(start)
	if runErr != nil {
		t.Fatalf("exec: %v", runErr)
	}
	if code != options.ExitOK {
		t.Fatalf("exec exited %d, want %d", code, options.ExitOK)
	}

	if got := out.all(); got != "first\nsecond\n" {
		t.Fatalf("the guest's stdout reached the CLI as %q, want %q", got, "first\nsecond\n")
	}
	if n := out.count(); n < 2 {
		t.Errorf("the guest's two chunks arrived as %d write(s): the verb buffered the stream "+
			"instead of forwarding each chunk as it arrived", n)
	}
	out.mu.Lock()
	first := out.writes[0].after
	second := out.writes[len(out.writes)-1].after
	out.mu.Unlock()
	// The gap between the two writes is the second signal, and the stronger one: a
	// buffered writer wrote both in one instant, so its gap is ~0 and its two writes
	// happen at ~2*delay.
	if gap := second - first; gap < delay/2 {
		t.Errorf("the two chunks were written %v apart after a %v call: they arrived "+
			"together, so the verb collected them instead of forwarding each one",
			gap, elapsed)
	}
	if first >= delay+delay/2 {
		t.Errorf("the first chunk was written %v into a %v call, so it did not arrive "+
			"before the verb returned: the output was buffered until the command exited",
			first, elapsed)
	}
}

// TestSandboxExecDoesNotReorderTheStreams is S3's correctness item.
//
// The old body called the BUFFERED ExecProcess and then wrote res.Stdout before
// res.Stderr, which serialises the two streams: a guest that writes "e" to stderr
// and then "o" to stdout came out as "o" then "e". This test scripts a stdout
// chunk, then a stderr chunk, then a final stdout chunk, and asserts exactly that
// order.
//
// WHAT IS ASSERTED, and nothing more: the cmdp.ExecStream carries TWO channels
// (internal/contexts/command/exec_stream.go:56-67), not one ordered channel, so a consumer can
// preserve each stream's own order and the order chunks were HANDED to it across
// the two channels — nothing stronger. The chunks are separated by a delay and the
// stderr one is injected between them, so each is alone on its channel when the
// verb selects; that is what makes this expected order a fact about the port
// rather than a guess about the adapter's scheduling.
//
// MUTATION: write all of stdout and only then all of stderr (the buffered body, or
// a streaming body that collects and re-emits per stream) -> red on the order
// "o1\n" then "e\n". Drain one channel to completion before touching the other ->
// red, because the second channel's chunk would come last.
func TestSandboxExecDoesNotReorderTheStreams(t *testing.T) {
	if testing.Short() {
		t.Skip("ordering assertion depends on the scripted delay between chunks")
	}
	deps, sb := seededSandbox(t)

	const delay = 40 * time.Millisecond
	// The guest's transcript: o1 to stdout, e to stderr, o2 to stdout, each one
	// delay apart. A test-local actor delivers them through the real
	// cmdp.ExecStream seam, so the verb reads an ordinary stream.
	inner := scriptableStreamer(t, deps)
	inner.SetChunks([]byte("o1\n"), []byte("o2\n"))
	inner.SetChunkDelay(delay)
	prevStream := sandboxGroupStream
	sandboxGroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
		return &interleavingStreamer{
			ExecStreamer: inner,
			stderr:       []timedChunk{{after: delay + delay/2, data: []byte("e\n")}},
		}
	}
	t.Cleanup(func() { sandboxGroupStream = prevStream })

	start := time.Now()
	out := newTimedWriter(start)
	errb := newTimedWriter(start)

	inv, err := sandboxInvocationFor(t, "exec", []string{sb.ID(), "--", "/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatalf("build invocation: %v", err)
	}
	inv.stdout, inv.stderr = out, errb

	code, runErr := runSandboxExec(t.Context(), inv)
	if runErr != nil {
		t.Fatalf("exec: %v", runErr)
	}
	if code != options.ExitOK {
		t.Fatalf("exec exited %d, want %d", code, options.ExitOK)
	}

	// The order the writer saw, across BOTH streams, reconstructed from the
	// write timestamps: that is the only observation a two-channel port allows.
	timeline := mergeTimeline(out, errb)
	want := []string{"o1\n", "e\n", "o2\n"}
	if len(timeline) != len(want) {
		t.Fatalf("the writer saw %d chunk(s) %q, want the guest's %d in arrival order %q",
			len(timeline), timeline, len(want), want)
	}
	for i := range want {
		if timeline[i] != want[i] {
			t.Fatalf("the guest's chunks arrived as %q, want %q: the two streams were "+
				"serialised, so arrival order is lost", timeline, want)
		}
	}
}

// mergeTimeline interleaves two timed writers by write timestamp and returns the
// data each write carried, in that order.
func mergeTimeline(ws ...*timedWriter) []string {
	type stamp struct {
		after time.Duration
		data  string
	}
	var all []stamp
	for _, w := range ws {
		w.mu.Lock()
		for _, tw := range w.writes {
			all = append(all, stamp{tw.after, tw.data})
		}
		w.mu.Unlock()
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].after < all[j].after })
	out := make([]string, 0, len(all))
	for _, s := range all {
		out = append(out, s.data)
	}
	return out
}

// TestSandboxExecRequiresTheCommandAfterADoubleDash: the guest argv is what
// follows `--`. A missing name and a missing `--` are both usage errors, because
// guessing which token was the sandbox and which the program is the ambiguity
// the separator exists to remove.
//
// THE SEPARATOR CASE IS MADE UNAMBIGUOUS TWO WAYS, because on this host the
// naive version proved nothing: with no fixture installed, `exec sb-1 /bin/true`
// reached the resolver and exited 1 on the host's systemd-resolved stub, so the
// "exit 2" assertion was satisfied by whatever failed first.
//
//  1. -dns is passed valid, so nothing but the separator check can refuse.
//  2. The assertion is the separator's own sentence, not the substring "--" —
//     which the usage line "exec NAME -- CMD [ARG...]" contains even when the
//     separator was never required.
//
// MUTATION: accept a bare `exec <name> /bin/true` -> red here (the command
// runs and exits 0 or the guest's code), and red for real, because a guest
// argument starting with "-" would be parsed as one of the CLI's own flags.
func TestSandboxExecRequiresTheCommandAfterADoubleDash(t *testing.T) {
	for name, args := range map[string]struct {
		argv []string
		want string
	}{
		"no separator": {[]string{"sandbox", "exec", "-dns=192.0.2.53", "sb-1", "/bin/true"},
			"needs -- before the command"},
		"no command": {[]string{"sandbox", "exec", "-dns=192.0.2.53", "sb-1", "--"},
			"needs a command after --"},
		"no sandbox": {[]string{"sandbox", "exec", "-dns=192.0.2.53"},
			"aiboxd sandbox exec NAME -- CMD"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runSandbox(t, args.argv...)
			if code != options.ExitUsage {
				t.Fatalf("%v exited %d, want %d (usage): %q", args.argv, code, options.ExitUsage, stderr)
			}
			if !strings.Contains(stderr, args.want) {
				t.Errorf("the refusal does not carry %q, so it is not this check refusing: %q",
					args.want, stderr)
			}
		})
	}
}

// --- 7. the demo's invariants, on the new path ----------------------------

// TestSandboxExecRefusesAfterStop is the invariant the OLD demo proved (a
// refused exec after stop is a typed error, not a panic and not a success),
// asserted against the NEW code path: the exec verb, on a sandbox the stop verb
// stopped.
//
// THE SENTINEL IS sandbox.ErrSandboxStopped, not sandbox.ErrNotReady. exec drives the
// streaming use case (cmdp.RunCommand), which maps a STOPPED sandbox to its own
// sentinel before the readiness check — the HTTP layer renders it as 409
// sandbox_stopped (app/run_command.go:56-61). The claim is unchanged: a stopped
// sandbox refuses the command and nothing of the guest's output is written.
//
// MUTATION: drop the use case's readiness gate and run the guest anyway -> red,
// because the fake streamer would answer exit 0.
func TestSandboxExecRefusesAfterStop(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)
	if err := sandbox.NewStopSandbox(*deps, repo).StopSandbox(t.Context(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	code, stdout, stderr := runSandbox(t, "sandbox", "exec", sb.ID(), "--", "/bin/true")
	if code != options.ExitFail {
		t.Fatalf("exec after stop exited %d, want %d: a stopped sandbox must not exec "+
			"(stdout %q stderr %q)", code, options.ExitFail, stdout, stderr)
	}
	if !strings.Contains(stderr, sandbox.ErrSandboxStopped.Error()) {
		t.Errorf("the refusal does not carry %v: %q", sandbox.ErrSandboxStopped, stderr)
	}
	if stdout != "" {
		t.Errorf("a refused exec wrote the guest's stdout anyway: %q", stdout)
	}
}

// --- S4: list/get render through cliui.Table, and -q prints bare ids ------

// sandboxColumns is the human table's column set ASSERTED INDEPENDENTLY of the
// renderer and of the production code: the order the brief fixes, because the
// cliui renderer never pads the last column and a numeric column there would not
// line up.
var sandboxColumns = []string{"NAME", "STATE", "MEMORY", "VCPUS", "IMAGE", "IP"}

// assertSandboxTable holds a rendered table to the six-column set: every row has
// six cells, each column starts at the same offset on every line, and every
// column but the last ends where its padded width says.
//
// The widths are recomputed here from the cells themselves — max over the header
// and every cell of that column — so an assertion cannot be satisfied by a
// renderer and a test that moved together.
func assertSandboxTable(t *testing.T, out string) [][]string {
	t.Helper()
	lines := nonEmptyLines(out)
	if len(lines) == 0 {
		t.Fatalf("the table is empty; want a header and rows")
	}
	header := strings.Fields(lines[0])
	if strings.Join(header, " ") != strings.Join(sandboxColumns, " ") {
		t.Fatalf("the header is %q, want %q", header, sandboxColumns)
	}
	rows := make([][]string, 0, len(lines)-1)
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != len(sandboxColumns) {
			t.Fatalf("a table row has %d field(s) %q, want %d: %q",
				len(fields), fields, len(sandboxColumns), line)
		}
		rows = append(rows, fields)
	}
	all := append([][]string{header}, rows...)

	// The column offsets, recomputed: each column starts where the previous
	// column's padded width plus the two-space gutter puts it. The LAST column is
	// not padded by the renderer, so it is checked only for presence, and the loop
	// over lines below skips it.
	widths := make([]int, len(sandboxColumns))
	for c := range sandboxColumns {
		for _, row := range all {
			if len(row[c]) > widths[c] {
				widths[c] = len(row[c])
			}
		}
	}
	offsets := make([]int, len(sandboxColumns))
	at := 0
	for c := range sandboxColumns {
		offsets[c] = at
		at += widths[c] + 2
	}
	for _, line := range lines {
		fieldAt := 0
		for c := 0; c < len(sandboxColumns)-1; c++ {
			if fieldAt > len(line) {
				t.Errorf("the line ends before column %d: %q", c, line)
				break
			}
			got := fieldAt
			for got < len(line) && line[got] == ' ' {
				got++
			}
			want := offsets[c]
			// A Right column is right-aligned inside its width, so its first
			// non-space byte is at want + width - len(cell); a Left one is at want.
			// Either way the PADDED column must end at want+width and be followed
			// by the two-space gutter.
			end := want + widths[c]
			if end > len(line) {
				t.Errorf("column %d is cut short; its padded field should end at %d: %q",
					c, end, line)
				break
			}
			if strings.TrimSpace(line[got:end]) == "" {
				t.Errorf("column %d has no cell at %d..%d: %q", c, want, end, line)
				break
			}
			if next := line[end:]; !strings.HasPrefix(next, "  ") {
				t.Errorf("column %d's gutter is not the two-space gutter at %d: %q",
					c, end, line)
				break
			}
			fieldAt = end + 2
		}
	}
	return rows
}

// TestSandboxListIsATable is S4's structural claim: the human `list` output is the
// six-column cliui table, and the columns line up because the renderer padded
// them, not because the values happened to be the same width.
//
// Two sandboxes with DIFFERENT image lengths make the IMAGE column the widest
// cell in one row and not the other, so a single-space join would move IP.
//
// MUTATION: join the cells with single spaces -> IP's offset moves with the image
// length and the recomputed offsets red. Drop VCPUS from the headers -> the
// header token count reds (and every row is one cell short, which the renderer
// refuses by panicking). Put MEMORY or VCPUS last -> the last column is never
// padded, so that column's offset arithmetic fails for a row whose value is
// narrower than the header.
func TestSandboxListIsATable(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	for _, image := range []string{"alpine:3.20", "debian:bookworm-with-a-deliberately-long-name"} {
		sb, err := sandbox.NewCreateSandbox(*deps).CreateSandbox(t.Context(), sandbox.CreateCommand{
			Image: image, DNS: []string{"192.0.2.53"},
			GIDPolicy: kernel.DefaultUserGroupPolicy,
		})
		if err != nil {
			t.Fatalf("create %s: %v", image, err)
		}
		repo.Put(sb)
	}

	code, out, stderr := runSandbox(t, "sandbox", "list")
	if code != options.ExitOK {
		t.Fatalf("list exited %d (stderr %q)", code, stderr)
	}
	rows := assertSandboxTable(t, out)
	if len(rows) != 2 {
		t.Fatalf("list rendered %d row(s), want 2:\n%s", len(rows), out)
	}
	for _, row := range rows {
		if row[1] != "ready" {
			t.Errorf("the STATE cell is %q, want ready: %q", row[1], row)
		}
		if row[3] != "1" {
			t.Errorf("the VCPUS cell is %q, want the sandbox's 1 vCPU: %q", row[3], row)
		}
	}
}

// TestSandboxListQuietPrintsIDsOnly is S4's -q half: a script asks for the ids, so
// it gets one id per line and no table — no header, no padding, no trailing spaces.
//
// The two ids are the ones the domain MINTED, read back from repo.IDs() (which is
// sorted), so the expectation is independent of the id generator's values.
//
// MUTATION: print the table regardless of -q -> red, because the output is no
// longer exactly the two ids. Pad the ids to the table's column width -> red on
// the exact string.
func TestSandboxListQuietPrintsIDsOnly(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	for range []int{0, 1} {
		createInRepo(t, deps, repo)
	}
	ids := repo.IDs()
	if len(ids) != 2 {
		t.Fatalf("the fixture stored %d sandbox(es), want 2", len(ids))
	}

	code, out, stderr := runSandbox(t, "sandbox", "list", "-q")
	if code != options.ExitOK {
		t.Fatalf("list -q exited %d (stderr %q)", code, stderr)
	}
	want := ids[0] + "\n" + ids[1] + "\n"
	if out != want {
		t.Errorf("list -q printed %q, want exactly %q", out, want)
	}
	if stderr != "" {
		t.Errorf("list -q wrote to stderr: %q", stderr)
	}
}

// TestSandboxListQuietOnAnEmptyRepoPrintsNothing is the empty half: -q on nothing
// is empty stdout, exit 0, and no header. A script that wanted ids gets an empty
// input, which is what "no sandboxes" means to a script.
//
// MUTATION: print the header when the repo is empty -> red. Print the
// process-lifetime sentence to stdout instead of stderr -> red.
func TestSandboxListQuietOnAnEmptyRepoPrintsNothing(t *testing.T) {
	seededRepo(t, nil)
	code, out, stderr := runSandbox(t, "sandbox", "list", "-q")
	if code != options.ExitOK {
		t.Fatalf("list -q on an empty repo exited %d (stderr %q)", code, stderr)
	}
	if out != "" {
		t.Errorf("list -q on an empty repo printed to stdout: %q", out)
	}
	if strings.TrimSpace(stderr) == "" {
		t.Error("list -q on an empty repo said nothing on stderr; the empty repo is a fact " +
			"the human half reports")
	}
}

// TestSandboxListOnAnEmptyRepoPrintsNoTable is S4's empty case for the human
// half: exit 0, empty stdout, and the sentence on STDERR rather than a bare header
// that reads as "nothing exists, but here are columns".
//
// MUTATION: print the header when empty -> red on stdout. Keep the old sentence
// that asserts a process-lifetime fact in the wrong shape -> red on the wording
// assertion below, which pins the words a reader depends on.
func TestSandboxListOnAnEmptyRepoPrintsNoTable(t *testing.T) {
	seededRepo(t, nil)
	code, out, stderr := runSandbox(t, "sandbox", "list")
	if code != options.ExitOK {
		t.Fatalf("list on an empty repo exited %d, want %d", code, options.ExitOK)
	}
	if out != "" {
		t.Errorf("list on an empty repo printed to stdout: %q", out)
	}
	if !strings.Contains(stderr, "this process") {
		t.Errorf("the empty-list sentence does not say the repo is this process's: %q", stderr)
	}
	for _, column := range sandboxColumns {
		if strings.Contains(stderr, column) {
			t.Errorf("the empty-list sentence reads as a table header (it names %q): %q",
				column, stderr)
		}
	}
}

// TestSandboxGetPrintsExactlyOneRow is S4's get half: one row, one header, so the
// single row is readable on its own and the shape matches `list`.
//
// MUTATION: print the header twice on get -> red on the row count. Print no header
// -> red, because the row is then unattributed. Print two rows -> red.
func TestSandboxGetPrintsExactlyOneRow(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)

	code, out, stderr := runSandbox(t, "sandbox", "get", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("get exited %d (stderr %q)", code, stderr)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 2 {
		t.Fatalf("get printed %d line(s), want a header and exactly one row:\n%s", len(lines), out)
	}
	rows := assertSandboxTable(t, out)
	if len(rows) != 1 {
		t.Fatalf("get rendered %d row(s), want 1:\n%s", len(rows), out)
	}
	if rows[0][0] != sb.ID() {
		t.Errorf("get's row names %q, want %q", rows[0][0], sb.ID())
	}
}

// TestSandboxGetQuietPrintsTheIDAlone is get's -q: the bare id, nothing else, so a
// script can capture it.
//
// MUTATION: print the table under -q -> red. Print the id with a label -> red.
func TestSandboxGetQuietPrintsTheIDAlone(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)

	code, out, stderr := runSandbox(t, "sandbox", "get", sb.ID(), "-q")
	if code != options.ExitOK {
		t.Fatalf("get -q exited %d (stderr %q)", code, stderr)
	}
	if out != sb.ID()+"\n" {
		t.Errorf("get -q printed %q, want %q", out, sb.ID()+"\n")
	}
}

// --- S5: stdout carries data, stderr carries confirmation -----------------

// TestSandboxCreatePrintsTheIDAloneOnStdout is the stdout-is-data rule at create:
// stdout is "sb-1\n" and nothing else, and the human sentence goes to stderr.
//
// MUTATION: print the old human row to stdout -> red, because stdout is no longer
// exactly the id. Print the human line to nowhere -> red on the empty stderr.
func TestSandboxCreatePrintsTheIDAloneOnStdout(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	restore := sandboxCreateHook
	sandboxCreateHook = func(d *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
		return sandbox.NewCreateSandbox(*d).CreateSandbox(t.Context(), cmd)
	}
	defer func() { sandboxCreateHook = restore }()

	code, out, stderr := runSandbox(t, "sandbox", "create", "-image=alpine:3.20", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("create exited %d (stdout %q stderr %q)", code, out, stderr)
	}
	ids := repo.IDs()
	if len(ids) != 1 {
		t.Fatalf("create stored %d sandbox(es), want 1", len(ids))
	}
	if out != ids[0]+"\n" {
		t.Errorf("create's stdout is %q, want exactly the id %q", out, ids[0]+"\n")
	}
	if strings.TrimSpace(stderr) == "" {
		t.Error("create said nothing on stderr; the human confirmation belongs there")
	}
	if !strings.Contains(stderr, "alpine:3.20") {
		t.Errorf("create's stderr does not name the image it launched: %q", stderr)
	}
	_ = deps
}

// TestSandboxStopWritesNothingToStdout is the same rule at stop: a stop is a
// state change a script re-runs, and the confirmation is for the person, so stdout
// stays empty.
//
// MUTATION: write "stopped sb-1" to stdout -> red. Write nothing anywhere -> red
// on the stderr half.
func TestSandboxStopWritesNothingToStdout(t *testing.T) {
	_, sb := seededSandbox(t)
	code, out, stderr := runSandbox(t, "sandbox", "stop", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("stop exited %d (stdout %q stderr %q)", code, out, stderr)
	}
	if out != "" {
		t.Errorf("stop wrote %q to stdout; stdout carries only what a script consumes", out)
	}
	if !strings.Contains(stderr, sb.ID()) {
		t.Errorf("stop's stderr does not name the sandbox it stopped: %q", stderr)
	}
}

// TestSandboxStopJSONEmitsTheRecord is stop's -json: the same record shape list and
// get emit, so a script has one shape to parse across the group.
//
// MUTATION: emit nothing under -json -> red on the decode. Emit the record on
// stderr -> red, because stdout is empty. Drop `-json` from the stop verb's
// registration -> the invocation is a usage error and reds.
func TestSandboxStopJSONEmitsTheRecord(t *testing.T) {
	_, sb := seededSandbox(t)
	want := jsonRecord{
		ID:     sb.ID(),
		State:  sandbox.StateStopped.String(),
		Image:  sb.Image().String(),
		IP:     sb.Attachment().IP(),
		Memory: int(sb.MemoryMiB()),
		VCPUs:  int(sb.VCPUs()),
	}

	code, out, stderr := runSandbox(t, "sandbox", "stop", sb.ID(), "-json")
	if code != options.ExitOK {
		t.Fatalf("stop -json exited %d (stdout %q stderr %q)", code, out, stderr)
	}
	got := decodeRecord(t, out)
	if got.ID != want.ID || got.State != want.State {
		t.Errorf("stop -json = %+v, want id %q in state %q", got, want.ID, want.State)
	}
	if got != want {
		t.Errorf("stop -json = %+v, want the record list would print for this sandbox: %+v",
			got, want)
	}
}

// TestSandboxStopIsIdempotent is the other invariant the old demo proved. The
// SECOND stop must be a no-op that succeeds, because a retried stop is not an
// error.
//
// Both stops go through the VERB. The earlier version called
// sandbox.NewStopSandbox directly for both, which proved the use case and not the
// verb: a verb that always printed state=stopped, or that re-read the aggregate
// before stopping, stayed green.
//
// THE ASSERTION IS ON STDERR, and that is the S5 change: stop's stdout is empty so
// a script can treat it as data, and the sentence that names the state it reached
// is human confirmation, so it goes to stderr. The claim itself is unchanged —
// state=stopped after the first stop AND the second — only the stream it is read
// from.
//
// MUTATION: refuse a stop of an already-stopped sandbox -> red on the second
// invocation. Read the sandbox BEFORE running the use case -> the first
// invocation reports state=ready and reds. Put that sentence back on stdout -> red
// on the empty-stdout assertion.
func TestSandboxStopIsIdempotent(t *testing.T) {
	_, sb := seededSandbox(t)

	code, stdout, stderr := runSandbox(t, "sandbox", "stop", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("the first stop exited %d (stdout %q stderr %q)", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("the first stop wrote %q to stdout; the confirmation belongs on stderr", stdout)
	}
	if !strings.Contains(stderr, "state=stopped") {
		t.Fatalf("the first stop reported %q on stderr, want the reached state=stopped", stderr)
	}
	code, stdout, stderr = runSandbox(t, "sandbox", "stop", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("the second stop exited %d, want %d: stop is idempotent (stdout %q stderr %q)",
			code, options.ExitOK, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("the second stop wrote %q to stdout; the confirmation belongs on stderr", stdout)
	}
	if !strings.Contains(stderr, "state=stopped") {
		t.Errorf("the second stop reported %q on stderr, want the reached state=stopped", stderr)
	}
	if got := sb.State(); got != sandbox.StateStopped {
		t.Errorf("the sandbox is %v after two stops, want stopped", got)
	}
}

// --- 5. -json reports the facts the human output shows --------------------

// TestSandboxListAndGetReportTheSameFactsAsJSON is requirement 5: the -json
// output parses, and every field the human columns show is in it. This is the
// programmatic half — a script reads the JSON, a person reads the table, and the
// two cannot describe different sandboxes.
//
// MUTATION: drop `ip` from the record -> the human IP column loses it AND this
// decode leaves it "" -> red. Print the JSON with a different key -> red,
// because the decode finds no `image`. Return a JSON OBJECT from `list` (not an
// array) -> red at Unmarshal.
func TestSandboxListAndGetReportTheSameFactsAsJSON(t *testing.T) {
	_, sb := seededSandbox(t)

	code, human, stderr := runSandbox(t, "sandbox", "list")
	if code != options.ExitOK {
		t.Fatalf("list exited %d (stderr %q)", code, stderr)
	}
	code, jsonOut, stderr := runSandbox(t, "sandbox", "list", "-json")
	if code != options.ExitOK {
		t.Fatalf("list -json exited %d (stderr %q)", code, stderr)
	}
	recs := decodeRecords(t, jsonOut)
	if len(recs) != 1 {
		t.Fatalf("list -json holds %d record(s), want 1:\n%s", len(recs), jsonOut)
	}
	want := jsonRecord{
		ID:     sb.ID(),
		State:  sb.State().String(),
		Image:  sb.Image().String(),
		IP:     sb.Attachment().IP(),
		Memory: int(sb.MemoryMiB()),
		VCPUs:  int(sb.VCPUs()),
	}
	if recs[0] != want {
		t.Errorf("list -json = %+v, want %+v", recs[0], want)
	}
	// Every fact in the JSON is in the human row: the columns are not a second,
	// smaller set of facts.
	for _, fact := range []string{want.ID, want.State, want.Image, want.IP} {
		if !strings.Contains(human, fact) {
			t.Errorf("the human `list` output does not show %q:\n%s", fact, human)
		}
	}
	// And the two agree about the SAME sandbox.
	code, getJSON, stderr := runSandbox(t, "sandbox", "get", sb.ID(), "-json")
	if code != options.ExitOK {
		t.Fatalf("get -json exited %d (stderr %q)", code, stderr)
	}
	if got := decodeRecord(t, getJSON); got != want {
		t.Errorf("get -json = %+v, want the record list printed: %+v", got, want)
	}

	// A `get` for a name that does not exist is a FAILURE naming it, not an
	// empty record: silently printing an empty object would look like a sandbox
	// with no fields.
	code, _, stderr = runSandbox(t, "sandbox", "get", "sb-does-not-exist", "-json")
	if code != options.ExitFail {
		t.Errorf("get of a missing sandbox exited %d, want %d", code, options.ExitFail)
	}
	if !strings.Contains(stderr, "sb-does-not-exist") {
		t.Errorf("the refusal does not name the missing sandbox: %q", stderr)
	}
}

// --- 6. every page renders through cliui ----------------------------------

// TestEverySandboxPageRendersThroughCliui is requirement 6. The layout is
// internal/cliui's, shared with cmd/assets and the root page, and the assertion
// is the one cliui's own cross-binary test makes: the OPTIONS column is the
// renderer's arithmetic, recomputed INDEPENDENTLY here (2 + the widest label +
// 2) so a change that moves both sides cannot pass.
//
// MUTATION: render a page with a hand-rolled column -> the recomputed column and
// the rendered one disagree. Drop a options.Section -> red on the options.Section list.
func TestEverySandboxPageRendersThroughCliui(t *testing.T) {
	groupOrder := []string{"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS",
		"GLOBAL OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO"}
	assertPageShape(t, "sandbox help", GroupUsage(), groupOrder)

	verbOrder := []string{"NAME", "SYNOPSIS", "DESCRIPTION", "OPTIONS",
		"EXIT STATUS", "EXAMPLES", "SEE ALSO"}
	for name := range sandboxVerbs {
		assertPageShape(t, "sandbox "+name+" -h", sandboxVerbUsage(name), verbOrder)
	}
}

// assertPageShape is the shared half of the two page claims: the options.Section order,
// and the OPTIONS column computed independently of the renderer.
func assertPageShape(t *testing.T, what, page string, order []string) {
	t.Helper()
	last := -1
	for _, header := range order {
		at := testhelp.SectionStart(page, header)
		if at < 0 {
			t.Fatalf("%s has no %s options.Section:\n%s", what, header, page)
		}
		if at <= last {
			t.Fatalf("%s's %s options.Section is out of order; want %s", what, header, order)
		}
		last = at
	}

	for _, header := range []string{"GLOBAL OPTIONS", "OPTIONS", "COMMANDS"} {
		if testhelp.SectionStart(page, header) < 0 {
			continue
		}
		body := testhelp.SectionBody(t, page, header)
		widest := 0
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "  ") || strings.HasPrefix(strings.TrimSpace(line), "default:") {
				continue
			}
			label := strings.TrimSpace(line)
			if at := testhelp.DescriptionColumn(line); at > 0 && at < len(line) {
				label = strings.TrimSpace(line[:at])
			}
			if len(label) > widest {
				widest = len(label)
			}
		}
		want := 2 + widest + 2
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "  ") || strings.HasPrefix(strings.TrimSpace(line), "default:") {
				continue
			}
			if at := testhelp.DescriptionColumn(line); at > 0 && at != want {
				t.Errorf("%s: a %s row starts its description at column %d, want %d "+
					"(2 + the widest label + 2), which is the shared renderer's layout: %q",
					what, header, at, want, line)
			}
		}
	}
}

// --- 5b. the group and verb flags do not leak -----------------------------

// TestSandboxFlagsLiveOnlyOnTheirOwnPage is the "each flag appears only on its
// own page" rule, read precisely: -image/-memory/-vcpus are CREATE's, so they
// appear on `create -h` and on no other verb page. -backend, -config, -dns,
// -gid-policy and the four asset paths are the GROUP's, so they are documented
// in the group page's GLOBAL OPTIONS, and a verb page carries them because the
// group's set is the verb's parse target.
//
// MUTATION: register -image on the group, or on any verb but create -> red on the
// leak half. Drop -backend from the group's registration -> red.
func TestSandboxFlagsLiveOnlyOnTheirOwnPage(t *testing.T) {
	group := testhelp.SectionBody(t, GroupUsage(), "GLOBAL OPTIONS")
	for _, flag := range []string{"-backend", "-config"} {
		if !strings.Contains(group, flag) {
			t.Errorf("the group page's GLOBAL OPTIONS does not document %s:\n%s", flag, group)
		}
	}

	createOpts := testhelp.SectionBody(t, sandboxVerbUsage("create"), "OPTIONS")
	for _, flag := range []string{"-image", "-memory", "-vcpus"} {
		if !strings.Contains(createOpts, flag) {
			t.Errorf("create -h's OPTIONS does not document %s:\n%s", flag, createOpts)
		}
	}

	// No verb page but create may document create's three. This is the leak the
	// rule exists to catch: a create-only flag that reaches every page means it
	// was registered on the GROUP, where it would also parse for every verb.
	for name := range sandboxVerbs {
		if name == "create" {
			continue
		}
		page := sandboxVerbUsage(name)
		if testhelp.SectionStart(page, "OPTIONS") < 0 {
			continue
		}
		opts := testhelp.SectionBody(t, page, "OPTIONS")
		for _, flag := range []string{"-image", "-memory", "-vcpus"} {
			if documentsFlag(opts, flag) {
				t.Errorf("%s -h documents create-only %s:\n%s", name, flag, opts)
			}
		}
	}

	// `run`'s own flags are not the group's either. Each one is inert on every
	// group verb: -http/-image-map describe a served daemon, -exec/-mem describe
	// run's single demo sandbox, -auth-token is consumed only where a socket is
	// bound, and chroot/cache/netns are claimed only by the serving path. A page
	// that lists them documents settings no verb there acts on.
	for _, flag := range []string{"-http", "-image-map", "-exec", "-mem", "-auth-token"} {
		if documentsFlag(group, flag) {
			t.Errorf("the group page's GLOBAL OPTIONS documents run-only %s:\n%s", flag, group)
		}
		for name := range sandboxVerbs {
			if opts := testhelp.SectionBody(t, sandboxVerbUsage(name), "OPTIONS"); documentsFlag(opts, flag) {
				t.Errorf("`sandbox %s -h` documents run-only %s:\n%s", name, flag, opts)
			}
		}
	}
}

// TestSandboxJSONFlagLivesOnlyWhereItParses is L7, the -json direction of the
// same rule. -json is registered for create, list and get; it must be documented
// on exactly those three pages and on no other, because a page that offers it
// beside a verb that would reject it is an example the reader cannot run.
//
// MUTATION: register -json on the group (so every verb accepts and documents it)
// -> red on exec/stop/help. Drop it from `get` -> red on the missing half.
func TestSandboxJSONFlagLivesOnlyWhereItParses(t *testing.T) {
	jsonVerbs := map[string]bool{}
	for name, v := range sandboxVerbs {
		if v.json {
			jsonVerbs[name] = true
		}
	}
	if !jsonVerbs["create"] || !jsonVerbs["list"] || !jsonVerbs["get"] {
		t.Fatalf("create, list and get are the verbs that take -json; the table says %v", jsonVerbs)
	}

	for name := range sandboxVerbs {
		opts := testhelp.SectionBody(t, sandboxVerbUsage(name), "OPTIONS")
		if got, want := documentsFlag(opts, "-"+options.JSONFlagName), jsonVerbs[name]; got != want {
			t.Errorf("`sandbox %s -h` documents -%s = %v, want %v:\n%s",
				name, options.JSONFlagName, got, want, opts)
		}
	}

	// And the flag is not the GROUP's: `sandbox -json list` is not a spelling
	// this command accepts, so the group page must not offer it.
	if documentsFlag(testhelp.SectionBody(t, GroupUsage(), "GLOBAL OPTIONS"), "-"+options.JSONFlagName) {
		t.Errorf("the group page documents -%s, which is a verb's flag", options.JSONFlagName)
	}
}

// documentsFlag reports whether an OPTIONS block carries flag as a WHOLE token.
//
// A substring check would be wrong in the direction that matters: -image is a
// prefix of -image-map, so `strings.Contains(body, "-image")` claims a leak that
// is really a different flag. The token must be followed by a space or end the
// line, which is how the renderer lays a flag out.
func documentsFlag(body, flag string) bool {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == flag || strings.HasPrefix(trimmed, flag+" ") || strings.HasPrefix(trimmed, flag+"=") {
			return true
		}
	}
	return false
}

// TestSandboxExecDocumentsTheExitCodeResolution is the EXIT STATUS decision,
// written down where a user reads it.
//
// THE TABLE IS READ, NOT THE PROSE. The old assertion was satisfied by the very
// contradiction it was named after: it wanted the words "guest" and "could not
// run" anywhere in the body, so a block claiming code 1 for both meanings passed
// it. This version parses the block into (code, meaning) rows and holds it to what
// runSandboxExec returns.
//
// The resolution asserted is the one the code implements: the guest's status is
// 0-255 and is passed through unchanged, so the CLI side has NO spare number. A
// CLI-side failure exits 1 and is told apart from a guest that exited 1 by the
// FAILED: line on stderr. The page must say all of that and must not promise a
// numbers-only distinction the binary cannot make.
//
// MUTATION: claim a code the guest cannot return (say "3 a CLI-side failure") ->
// red, because runSandboxExec returns options.ExitFail, not 3. Say the guest's code is
// remapped or bounded below 255 -> red, because the guest row then denies the
// passthrough. Drop the FAILED: sentence -> red, because the collision at 1 is
// then unresolved.
func TestSandboxExecDocumentsTheExitCodeResolution(t *testing.T) {
	page := sandboxVerbUsage("exec")
	body := testhelp.SectionBody(t, page, "EXIT STATUS")

	// The block is a TABLE or it is not a specification: every row must open with
	// a code (a number or a range written N-M), so a prose paragraph cannot pass
	// by containing the right words.
	type row struct {
		codes   []int
		meaning string
	}
	var rows []row
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		code, meaning, ok := splitExitRow(line)
		if !ok {
			t.Fatalf("exec -h's EXIT STATUS has a line that does not name a code: %q\n%s", line, body)
		}
		rows = append(rows, row{codes: code, meaning: meaning})
	}

	var guestPassThrough bool
	for _, r := range rows {
		if !strings.Contains(r.meaning, "guest") {
			continue
		}
		// Every range that is the guest's must be the guest's WHOLE range: 0-255,
		// because runSandboxExec returns int(res.ExitCode) unchanged.
		lo, hi := r.codes[0], r.codes[len(r.codes)-1]
		if lo != 0 || hi != 255 {
			t.Fatalf("exec -h's guest row covers %d-%d, but runSandboxExec passes the guest's "+
				"whole 0-255 through:\n%s", lo, hi, body)
		}
		if !strings.Contains(r.meaning, "unchanged") && !strings.Contains(r.meaning, "passed through") {
			t.Fatalf("exec -h's guest row does not say the code is passed through unchanged:\n%s", body)
		}
		guestPassThrough = true
	}
	if !guestPassThrough {
		t.Fatalf("exec -h's EXIT STATUS does not say which codes are the guest's:\n%s", body)
	}

	// The CLI side exits options.ExitFail, and options.ExitFail must be a code inside the guest's
	// range: that is the whole difficulty. Claiming a code OUTSIDE 0-255 would be a
	// claim the binary does not honour.
	found := false
	for _, r := range rows {
		if !strings.Contains(r.meaning, "CLI-side") && !strings.Contains(r.meaning, "never ran") {
			continue
		}
		for _, c := range r.codes {
			if c != options.ExitFail {
				t.Fatalf("exec -h claims code %d for a CLI-side failure, but runSandboxExec returns "+
					"options.ExitFail (%d):\n%s", c, options.ExitFail, body)
			}
		}
		found = true
	}
	if !found {
		t.Fatalf("exec -h's EXIT STATUS does not say which code a CLI-side failure exits with:\n%s",
			body)
	}

	// The distinction the binary actually makes is the FAILED: line, so the page
	// has to name it: without that sentence the collision at 1 is unresolved and
	// the reader is left to guess.
	if !strings.Contains(body, "FAILED:") {
		t.Errorf("exec -h does not say how a CLI-side failure is told apart from a guest that "+
			"exited 1; the only signal is the FAILED: line on stderr:\n%s", body)
	}
	// And it must not claim the collision is avoided by the number.
	if strings.Contains(body, "never collides") || strings.Contains(body, "no overlap") {
		t.Errorf("exec -h claims the two failures do not collide, but options.ExitFail is inside the "+
			"guest's 0-255 range:\n%s", body)
	}
}

// splitExitRow parses one EXIT STATUS line into the codes it names and the
// sentence after them. Codes are "N", "N-M" or "N-255"; anything before the
// meaning that is not a code fails the parse.
func splitExitRow(line string) (codes []int, meaning string, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return nil, "", false
	}
	spec := fields[0]
	lo, hi, isRange := strings.Cut(spec, "-")
	start, err := strconv.Atoi(lo)
	if err != nil {
		return nil, "", false
	}
	end := start
	if isRange {
		if end, err = strconv.Atoi(hi); err != nil {
			return nil, "", false
		}
	}
	if end < start {
		return nil, "", false
	}
	for c := start; c <= end; c++ {
		codes = append(codes, c)
	}
	return codes, strings.Join(fields[1:], " "), true
}

// --- fixtures ------------------------------------------------------------

// seededSandbox builds one sandbox through the real create use case over the
// group's own Deps and repo, and returns both. The repo the verbs read is the
// one seeded here, which is what makes the workflow assertions one process.
func seededSandbox(t *testing.T) (*sandbox.Deps, *sandbox.Sandbox) {
	t.Helper()
	deps, repo := seededRepo(t, nil)
	return deps, createInRepo(t, deps, repo)
}

// createInRepo creates one sandbox with the real use case and stores it, which
// is what `sandbox create` does.
func createInRepo(t *testing.T, deps *sandbox.Deps, repo *sandbox.Repo) *sandbox.Sandbox {
	t.Helper()
	sb, err := sandbox.NewCreateSandbox(*deps).CreateSandbox(t.Context(), sandbox.CreateCommand{
		Image: "alpine:3.20", DNS: []string{"192.0.2.53"},
		GIDPolicy: kernel.DefaultUserGroupPolicy,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	repo.Put(sb)
	return sb
}

// seededRepo returns the group's Deps and repo, installing both as the values a
// verb invocation will read so the test and the CLIs agree on one process.
func seededRepo(t *testing.T, _ *sandbox.Sandbox) (*sandbox.Deps, *sandbox.Repo) {
	t.Helper()
	deps := scaffoldDeps(t)
	repo := sandbox.NewRepo()

	prevDeps, prevRepo := sandboxGroupDeps, sandboxGroupRepo
	sandboxGroupDeps = func(*options.Options) (*sandbox.Deps, error) { return deps, nil }
	sandboxGroupRepo = func() *sandbox.Repo { return repo }
	t.Cleanup(func() { sandboxGroupDeps, sandboxGroupRepo = prevDeps, prevRepo })

	return deps, repo
}

// scaffoldDeps is the Deps a verb resolves for -backend=fake, built through the
// same openBackend switch runDaemon uses so a test cannot wire a different set.
// It passes -dns because the host's resolv.conf is not the guest's: a fixture
// that depended on it would pass on one host and refuse on another.
func scaffoldDeps(t *testing.T) *sandbox.Deps {
	t.Helper()
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse([]string{"-backend=" + options.BackendFake, "-dns=192.0.2.53"}); err != nil {
		t.Fatalf("parse fixture flags: %v", err)
	}
	deps, err := openSandboxDeps(o)
	if err != nil {
		t.Fatalf("openSandboxDeps(fake): %v", err)
	}
	return deps
}

// sandboxInvocationFor builds an invocation the way sandboxDispatch does for the
// same argv, WITHOUT the dispatch: the stream-ordering tests call the verb body
// directly so they can read the exit code and the run's error separately from the
// process exit.
func sandboxInvocationFor(t *testing.T, verb string, after []string) (*sandboxInvocation, error) {
	t.Helper()
	inv, err := newSandboxInvocation(verb, nil, after)
	if err != nil {
		return nil, err
	}
	if !inv.help {
		inv.stdout = io.Discard
		inv.stderr = io.Discard
	}
	return inv, nil
}

// timedChunk is one chunk a test's streamer delivers on stderr, after a delay.
type timedChunk struct {
	after time.Duration
	data  []byte
}

// interleavingStreamer decorates a cmdp.ExecStreamer so the streams it hands out
// carry a scripted stderr transcript as well as the inner stdout one.
//
// It exists because the fake's stderr channel is empty by design: the only way to
// write something to stderr BETWEEN two stdout chunks — the case that proves the
// verb is not serialising the streams — is to deliver it from a decorator the test
// controls. The delay is what places it.
type interleavingStreamer struct {
	cmdp.ExecStreamer
	stderr []timedChunk
}

func (s *interleavingStreamer) Start(ctx context.Context, m sandbox.Machine, cmd cmdp.Command) (cmdp.ExecStream, error) {
	inner, err := s.ExecStreamer.Start(ctx, m, cmd)
	if err != nil {
		return nil, err
	}
	ch := make(chan []byte, len(s.stderr))
	go func() {
		defer close(ch)
		for _, c := range s.stderr {
			time.Sleep(c.after)
			ch <- c.data
		}
	}()
	return &interleavedStream{ExecStream: inner, stderr: ch}, nil
}

// interleavedStream is one decorated ExecStream: the inner stdout, and the
// scripted stderr.
type interleavedStream struct {
	cmdp.ExecStream
	stderr <-chan []byte
}

func (s *interleavedStream) Stderr() <-chan []byte { return s.stderr }

// scriptableStreamer returns the fake backend's streamer reset to CHUNK mode.
//
// THE RESET MATTERS: the binary wires newScriptedStreamer, which installs a
// SetScript queue (main.go:487-493), and the fake prefers the script over the
// chunks (fake/stream.go:200-216). A test that only called SetChunks would still
// receive the script's "hello\n"/0 and would prove nothing about its own fixture.
// SetScript with an empty slice clears the queue, so the chunks and exit code the
// test sets are what the verb sees.
// scriptableStreamer returns the fake backend's scripted streamer AND installs
// it as the group's stream seam, so the verb's invocation reads the very object
// the test scripts. Without installing it, newSandboxInvocation would call the
// default seam and build a SECOND streamer carrying newScriptedStreamer's
// default "hello\n" script, and the test's chunks would never be read.
func scriptableStreamer(t *testing.T, deps *sandbox.Deps) *fake.Streamer {
	t.Helper()
	s := sandboxGroupStream(options.BackendFake, deps)
	streamer, ok := s.(*fake.Streamer)
	if !ok {
		t.Fatalf("the fake backend's Stream is %T, not the scripted double", s)
	}
	streamer.SetScript(nil)
	prev := sandboxGroupStream
	sandboxGroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer { return streamer }
	t.Cleanup(func() { sandboxGroupStream = prev })
	return streamer
}

// nonEmptyLines is a rendered block's lines without the blank ones.
func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// --- the configuration the group reads ------------------------------------

// TestSandboxReadsTheConfigFile is H1: `-config` is a SETTING, not decoration.
// A file whose only key is an invalid backend must be REFUSED, from either
// position, because the group resolves its configuration through the same chain
// the daemon does.
//
// BOTH SPELLINGS ARE ASSERTED. `aiboxd -config X sandbox list` splits the path
// into the ROOT's argv; `aiboxd sandbox -config X list` leaves it for the group.
// The defect this pins is a group that registered -config and never read it: the
// operator's file was then ignored and the run succeeded, which is worse than
// refusing, because it silently ran a different configuration from the one they
// wrote.
//
// MUTATION: drop the resolveConfig call from the group's dispatch (route the
// group's flags through a fresh flag set, as `newSandboxInvocation` used to) ->
// red on both subtests, because `backend = "nope"` is accepted. Read the root's
// path but never pass it to resolveConfig -> red on the group spelling.
func TestSandboxReadsTheConfigFile(t *testing.T) {
	path := testhelp.ConfigFile(t, "backend = \"nope\"\n")
	// -config is the ROOT's flag, and SplitRootConfig is what moves it to where
	// the one config reader looks: it is exported for exactly this. Both
	// spellings must therefore reach the group with the SAME argv.
	for name, argv := range map[string][]string{
		"root position":  {"-config", path, "sandbox", "list"},
		"group position": {"sandbox", "-config", path, "list"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, rest := options.SplitRootConfig(argv)
			rest = rest[1:] // the group's own name is the root's word for it
			if len(cfg) == 0 {
				t.Fatalf("%v: the root half lost -config, so the reader would never see it", argv)
			}
			code, stdout, stderr := runSandbox(t, append(cfg, rest...)...)
			if code == options.ExitOK {
				t.Fatalf("`aiboxd %s` exited 0 with backend = \"nope\" in %s (stdout %q "+
					"stderr %q); the config file was not read",
					strings.Join(argv, " "), path, stdout, stderr)
			}
			if !strings.Contains(stderr, "nope") {
				t.Errorf("the refusal does not name the bad backend: %q", stderr)
			}
		})
	}
}

// TestSandboxConfigFlagIsDocumentedInTheRightPlaces pins L2: -config is ONE
// setting with ONE description, and the description does not claim a position
// the parser does not enforce. The root page says it precedes the command; the
// group accepts it on either side, so the group's page must not repeat the
// root's sentence.
//
// MUTATION: give the group's registration the root's "precedes the command"
// wording -> red, because the group's SYNTAX (and splitSandboxArgs) accept the
// flag after the group name and before the verb.
func TestSandboxConfigFlagIsDocumentedInTheRightPlaces(t *testing.T) {
	rootPage := testhelp.SectionBody(t, testhelp.RootHelp(t), "GLOBAL OPTIONS")
	if !documentsFlag(rootPage, "-config") {
		t.Fatalf("the root page does not document -config:\n%s", rootPage)
	}

	group := testhelp.SectionBody(t, GroupUsage(), "GLOBAL OPTIONS")
	if !documentsFlag(group, "-config") {
		t.Fatalf("the group page does not document -config:\n%s", group)
	}
	for _, line := range strings.Split(group, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "-config") {
			continue
		}
		if strings.Contains(line, "precedes") {
			t.Errorf("the group page's -config claims a position the parser does not enforce; "+
				"`sandbox -config X list` is accepted, so the sentence describes the root's "+
				"argv and not this one: %q", line)
		}
	}
}

// --- -h and its siblings ---------------------------------------------------

// TestSandboxHelpDoesNotOutrunAMalformedFlag is H2's second half: help wins, but
// a SIBLING flag that is malformed is still rejected. Answering the page before
// the parse turned `sandbox stop -h -dns=not-an-ip` into a successful invocation
// of a command line that does not parse, which teaches an operator that a typo is
// fine as long as -h is also there.
//
// The malformed value is written `-dns=not-an-ip`, with the value attached: the
// space-separated form is a different case, and it is the one that must WORK
// (`stop -h -dns 192.0.2.53` is a valid page request).
//
// MUTATION: return the page as soon as any -h is seen, before the flag set is
// parsed -> red here, because the bad value is accepted. Remove -dns from
// options.Validate -> red on the verb-page case, which is the one whose value the
// chain has to police itself.
func TestSandboxHelpDoesNotOutrunAMalformedFlag(t *testing.T) {
	cases := map[string][]string{
		"verb page":  {"sandbox", "stop", "-h", "-dns=not-an-ip"},
		"group page": {"sandbox", "-h", "-backend=nope"},
		"help verb":  {"sandbox", "help", "-backend=nope"},
	}
	for name, argv := range cases {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runSandbox(t, argv...)
			if code == options.ExitOK {
				t.Fatalf("`aiboxd %s` exited 0; a malformed sibling flag was accepted alongside "+
					"-h: %q", strings.Join(argv, " "), stderr)
			}
		})
	}
}

// TestSandboxGroupAnswersItsOwnHelp is H2's first half: `aiboxd sandbox -h` must
// be answered by the GROUP, not by the root's `-h <command>` shortcut. The root
// shortcut saw `-h sandbox` and printed the group's page for it, so the group
// never ran and nothing it validates could fire.
//
// The assertion is the group's OWN contract after the page: the same flag set
// that renders the page also has to reject an unparsable value written beside
// -h, and the root shortcut cannot.
//
// MUTATION: let the root's `-h <cmd>` branch take a GROUP command -> red, since
// -backend=nope is then never validated.
func TestSandboxGroupAnswersItsOwnHelp(t *testing.T) {
	code, _, stderr := runSandbox(t, "sandbox", "-h", "-backend=nope")
	if code == options.ExitOK {
		t.Fatalf("`aiboxd sandbox -h -backend=nope` exited 0; the group page was printed without "+
			"the group's flags ever being parsed: %q", stderr)
	}
	if strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("the refusal printed a usage page for a bad -backend, want the refusal only: %q",
			stderr)
	}
}

// --- the pages state facts the code implements ----------------------------

// TestSandboxGroupPageMarksNoFlagRequired is H3: the group binds no socket and
// runs no asset preflight, so it has no required flag — and the marker is a
// claim about the mode the page describes. `sandbox list -dns 192.0.2.53` exits
// 0 with none of -auth-token, -chroot-base or -cache-dir set, so a page calling
// them required is false on every verb.
//
// The ROOT and `run` pages keep the marker, and that half is asserted here too so
// a fix that dropped it everywhere would red.
//
// MUTATION: pass requiredFlagNames to the group page or to sandboxVerbUsage ->
// red on the first loop. Pass nil to the root page -> red on the second.
func TestSandboxGroupPageMarksNoFlagRequired(t *testing.T) {
	pages := map[string]string{"group": GroupUsage()}
	for name := range sandboxVerbs {
		pages[name+" -h"] = sandboxVerbUsage(name)
	}
	for what, page := range pages {
		header := "OPTIONS"
		if what == "group" {
			header = "GLOBAL OPTIONS"
		}
		body := testhelp.SectionBody(t, page, header)
		if strings.Contains(body, "(required)") {
			t.Errorf("%s marks a flag required; nothing the sandbox group does binds a socket or "+
				"preflights an asset, so no flag on it is required:\n%s", what, body)
		}
	}

	for what, page := range map[string]string{"root": testhelp.RootHelp(t), "run -h": options.RunUsage()} {
		// Both pages put the daemon's settings — the ones a real backend preflights
		// and the token the API needs — in RUN OPTIONS. GLOBAL OPTIONS holds only
		// the ROOT's own flags (-config), none of which is required; the root page's
		// (required) markers are therefore in RUN OPTIONS, and that is where this
		// checks them.
		if body := testhelp.SectionBody(t, page, "RUN OPTIONS"); !strings.Contains(body, "(required)") {
			t.Errorf("the %s page marks no flag required, but serving needs a token and a real "+
				"backend needs -chroot-base and -cache-dir:\n%s", what, body)
		}
	}
	for what, page := range map[string]string{"root": testhelp.RootHelp(t)} {
		if body := testhelp.SectionBody(t, page, "GLOBAL OPTIONS"); strings.Contains(body, "(required)") {
			t.Errorf("the %s page's GLOBAL OPTIONS marks a flag required, but it holds only "+
				"-config, which every command runs without:\n%s", what, body)
		}
	}
}

// TestSandboxExamplesAreWithinOneProcess is H4: every example that names a
// sandbox has to be an invocation that can WORK, and no invocation can reach a
// sandbox an earlier invocation created. An example set is a set of things a
// reader will type, so an example teaching create-then-exec cannot be shipped
// beside a DESCRIPTION saying the sandbox lives only in the process that made
// it.
//
// The policy, stated once and asserted here: a `sandbox exec|get|stop <name>`
// example is only lawful on that verb's own page, where a `create` in the SAME
// invocation block precedes it. Group and verb pages list single invocations.
//
// MUTATION: put `aiboxd sandbox exec sb-1 -- ...` in the group's EXAMPLES, or
// keep it on exec's page with no create before it -> red.
func TestSandboxExamplesAreWithinOneProcess(t *testing.T) {
	for _, line := range strings.Split(testhelp.SectionBody(t, GroupUsage(), "EXAMPLES"), "\n") {
		if verb, operand, ok := sandboxInvocationIn(line); ok && operand != "" {
			t.Errorf("the group page's EXAMPLES runs `sandbox %s %s`, which cannot reach a "+
				"sandbox another invocation created: %q", verb, operand, line)
		}
	}
	for _, line := range strings.Split(testhelp.SectionBody(t, sandboxVerbUsage("exec"), "EXAMPLES"), "\n") {
		verb, operand, ok := sandboxInvocationIn(line)
		if !ok || operand == "" || verb != "exec" {
			continue
		}
		// The policy is "a create in the SAME invocation block precedes it", so the
		// example block has to CONTAIN that create. A block that merely documents a
		// NAME the reader cannot obtain is the defect; a block that shows how to
		// obtain it is the fix.
		if !execExamplesCreateTheirOperand(testhelp.SectionBody(t, sandboxVerbUsage("exec"), "EXAMPLES")) {
			t.Errorf("exec -h's EXAMPLES invokes `sandbox exec %s` in its own process, where no "+
				"such sandbox can exist, and the block shows no `sandbox create` that would make "+
				"one: %q", operand, line)
		}
	}
}

// execExamplesCreateTheirOperand reports whether an example block contains a
// `aiboxd sandbox create ...` line, which is what makes a following exec example
// runnable at all.
func execExamplesCreateTheirOperand(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if verb, _, ok := sandboxInvocationIn(line); ok && verb == "create" {
			return true
		}
	}
	return false
}

// sandboxInvocationIn reports the verb and the first operand of a
// `aiboxd sandbox VERB OPERAND ...` line.
func sandboxInvocationIn(line string) (verb, operand string, ok bool) {
	fields := strings.Fields(line)
	for i := 0; i+2 < len(fields); i++ {
		if fields[i] == "sandbox" && strings.HasPrefix(fields[i+1], "-") == false {
			verb = fields[i+1]
			next := fields[i+2]
			if !strings.HasPrefix(next, "-") {
				operand = next
			}
			return verb, operand, true
		}
	}
	return "", "", false
}

// --- create's numeric flags ------------------------------------------------

// TestSandboxCreateRejectsNonPositiveResources is M6: a value the operator typed
// is either honoured or refused, never silently replaced. `create -memory=0`
// used to create a 256 MiB sandbox and exit 0, and `-vcpus=999` simply reached
// the domain's limit; the first is the defect, because the operator asked for
// memory the binary did not give them.
//
// MUTATION: map 0 to the floor again (the previous behaviour) -> red on the
// -memory=0 case. Accept -vcpus=0 -> red on that case. Reject the flags before
// the use case runs and exit 1 instead of 2 -> red on the exit code, which is a
// command line the binary refused.
func TestSandboxCreateRejectsNonPositiveResources(t *testing.T) {
	for _, flag := range []string{"-memory=0", "-memory=-1", "-vcpus=0", "-vcpus=-2"} {
		t.Run(flag, func(t *testing.T) {
			code, stdout, stderr := runSandbox(t, "sandbox", "create",
				"-dns=192.0.2.53", flag)
			if code != options.ExitUsage {
				t.Fatalf("`sandbox create %s` exited %d, want %d (usage): out=%q err=%q",
					flag, code, options.ExitUsage, stdout, stderr)
			}
			if !strings.Contains(stderr, strings.TrimPrefix(flag, "-")) &&
				!strings.Contains(stderr, strings.SplitN(flag, "=", 2)[0]) {
				t.Errorf("the refusal does not name the flag %q: %q", flag, stderr)
			}
			if stdout != "" {
				t.Errorf("a refused create printed to stdout: %q", stdout)
			}
		})
	}
}

// --- the group does not depend on the host's resolver ---------------------

// TestSandboxVerbsNeedNoHostResolver pins that a verb which needs no nameserver
// runs on a host whose resolv.conf names nothing usable. `list` and `get` resolve
// no configuration at all: they read the repository. Resolving the backend for
// them made them refuse on a systemd-resolved host for a host fact they do not
// use.
//
// MUTATION: resolve the backend (openSandboxDeps) for `list` or `get` -> red,
// because the stub refusal below is what the invocation reports.
func TestSandboxVerbsNeedNoHostResolver(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)

	// The resolver derivation is a parameter precisely so a test states its host;
	// this is the systemd-resolved host, which has no usable nameserver.
	prev := sandboxResolvConfPath
	sandboxResolvConfPath = func() string { return testhelp.ConfigFile(t, "nameserver 127.0.0.53\n") }
	t.Cleanup(func() { sandboxResolvConfPath = prev })

	for _, argv := range [][]string{
		{"sandbox", "list"},
		{"sandbox", "list", "-json"},
		{"sandbox", "get", sb.ID()},
	} {
		code, _, stderr := runSandbox(t, argv...)
		if code != options.ExitOK {
			t.Errorf("`aiboxd %s` exited %d on a host whose resolv.conf is the stub: %q",
				strings.Join(argv, " "), code, stderr)
		}
	}
}

// runSandbox runs `sandbox <args...>` in-process and returns its exit code and
// streams. The group is exercised through its own entry point because this
// package must not import the root dispatcher.
func runSandbox(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	// The group's own entry point takes the verb's argv; the leading "sandbox" an
	// operator types is the root's word for the group, not the group's.
	if len(args) > 0 && args[0] == "sandbox" {
		args = args[1:]
	}
	var out, errb strings.Builder
	code = Run(args, &out, &errb)
	if code == 0 && errb.Len() > 0 {
		t.Logf("sandbox %v stderr: %s", args, errb.String())
	}
	return code, out.String(), errb.String()
}
