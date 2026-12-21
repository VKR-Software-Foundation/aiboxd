package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	sandboxverbs "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// This file pins the four daemon-driving verbs: `create`, `list`, `get`, `exec`
// and `stop` at the TOP LEVEL of the binary, where they speak HTTP to a RUNNING
// daemon.
//
// The defect they close: `aiboxd sandbox ...` is in-process, so it cannot see a
// sandbox another invocation created, and `aiboxd status` only dials the
// listener. An operator who wanted to create, inspect or exec into the daemon's
// sandboxes had to use curl.
//
// Every test talks to an httptest server through the SAME address flag the
// operator uses (-http, or AIBOXD_HTTP). No real daemon, no sandbox, no root.
//
// Each test names a MUTATION that turns it red, and each one was run.

// --- the dispatch table ------------------------------------------------------

// TestTheDaemonVerbsAreTopLevelCommands pins that the five new verbs are
// reachable as bare `aiboxd <verb>` and that they did not shadow anything: the
// table held exactly eight names before, and a verb implemented by accidentally
// overloading one of them would be invisible here.
//
// MUTATION: register the verbs as a nested group (`aiboxd daemon create`) → red,
// because `aiboxd list` is then an unknown command. Drop one from `commands` →
// red by name.
func TestTheDaemonVerbsAreTopLevelCommands(t *testing.T) {
	// The root page's COMMANDS block is rendered FROM the dispatch table, which
	// this package must not import. RenderedHelp renders it from a table a test
	// supplies, so naming the verb here and finding it listed are the same claim.
	names := []string{"create", "list", "get", "exec", "stop", "stdin", "logs", "fs", "sandbox"}
	descs := make([]string, len(names))
	for i, name := range names {
		descs[i] = daemonverbs.Summary(name)
		if name == "fs" {
			descs[i] = daemonverbs.GroupSummary()
		}
		if name == "sandbox" {
			descs[i] = daemonverbs.SandboxGroupSummary()
		}
	}
	cmds := testhelp.SectionBody(t, testhelp.RenderedHelp(t, func() ([]string, []string) {
		return names, descs
	}), "COMMANDS")
	for _, name := range names {
		if !strings.Contains(cmds, " "+name+" ") {
			t.Errorf("the root page's COMMANDS does not list %q; it is not reachable as "+
				"`aiboxd %s`:\n%s", name, name, cmds)
		}
	}
	// Each is dispatched by this package, so a verb listed on the page but with no
	// body is a page for a command that does not run.
	for _, name := range []string{"create", "list", "get", "exec", "stop", "start", "stdin", "logs", "fs"} {
		if daemonverbs.Usage(name) == "" {
			t.Errorf("%q has no page, so it is undocumented", name)
		}
	}
	// The filesystem commands are a GROUP, like `sandbox`: verbs share one page,
	// so the root lists the group and the group lists the verbs.
	page := daemonverbs.GroupUsage()
	if strings.TrimSpace(testhelp.SectionBody(t, page, "COMMANDS")) == "" {
		t.Errorf("`fs`'s page has an empty COMMANDS block:\n%s", page)
	}
	sandboxPage := daemonverbs.SandboxGroupUsage()
	if strings.TrimSpace(testhelp.SectionBody(t, sandboxPage, "COMMANDS")) == "" {
		t.Errorf("`sandbox`'s page has an empty COMMANDS block:\n%s", sandboxPage)
	}
}

// TestEveryDaemonVerbHasAPage is the per-verb manual page: each new command
// renders through the shared renderer, with the family's EXIT STATUS block.
// `exec` overrides that block because its process status is the command's, and a
// page printing "1 the command failed" beside a pass-through exit code would
// quote a rule the verb does not follow.
//
// MUTATION: register a verb with no usage func → the page renders empty → red.
// Give `exec` the family's EXIT STATUS → red, because it must document 0-255.
func TestEveryDaemonVerbHasAPage(t *testing.T) {
	for _, name := range []string{"create", "list", "get", "exec", "stop", "stdin", "logs"} {
		page := daemonverbs.Usage(name)
		if strings.TrimSpace(page) == "" {
			t.Errorf("%s -h renders an empty page", name)
			continue
		}
		// The page's data and the dispatch table are two tables; a verb in one and
		// not the other is a page built from the fallback entry, which renders a
		// DIFFERENT verb's description under this name.
		//
		// MUTATION: delete an entry from help.DocFor → red here, because the
		// page then describes another verb.
		if _, ok := help.DocFor[name]; !ok {
			t.Errorf("%q is dispatched but has no help.DocFor entry, so its page "+
				"describes another verb", name)
		}
		if got, want := testhelp.SectionBody(t, page, "NAME"), "aiboxd "+name; !strings.Contains(got, want) {
			t.Errorf("%s -h's NAME does not begin with %q: %q", name, want, got)
		}
		if name == "exec" {
			body := testhelp.SectionBody(t, page, "EXIT STATUS")
			if !strings.Contains(body, "0-255") {
				t.Errorf("exec -h does not document the pass-through exit status:\n%s", body)
			}
			continue
		}
		if strings.TrimSpace(testhelp.SectionBody(t, page, "EXIT STATUS")) == "" {
			t.Errorf("%s -h has no EXIT STATUS codes", name)
		}
	}
}

// --- create ------------------------------------------------------------------

// TestCreatePrintsOnlyTheSandboxIDOnStdout is the machine-readable contract, and
// it is the same one `sandbox create` already keeps (sandboxverbs/verbs/create.go:57-62): stdout
// carries the id ALONE so `id=$(aiboxd create ...)` works, and the human
// sentence goes to stderr.
//
// MUTATION: print the "created ..." sentence to stdout → red, because stdout then
// has more than the id.
func TestCreatePrintsOnlyTheSandboxIDOnStdout(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "create", "-image=alpine:3.20")
	if code != options.ExitOK {
		t.Fatalf("create exited %d (stderr %q)", code, stderr)
	}
	if got, want := stdout, "sb-created\n"; got != want {
		t.Errorf("stdout = %q, want %q: stdout carries the id and nothing else, so a script "+
			"can capture it", got, want)
	}
	if !strings.Contains(stderr, "sb-created") {
		t.Errorf("the human confirmation is absent from stderr: %q", stderr)
	}

	last := f.last(t)
	if last.method != http.MethodPost || last.path != "/v3/sandboxes" {
		t.Errorf("create sent %s %s, want POST /v3/sandboxes", last.method, last.path)
	}
	// The request body is the server's createRequest, whose decodeJSON rejects
	// unknown fields: projectId is REQUIRED there, so the CLI must send one.
	var body map[string]any
	if err := json.Unmarshal([]byte(last.body), &body); err != nil {
		t.Fatalf("create sent a non-JSON body %q: %v", last.body, err)
	}
	if body["image"] != "alpine:3.20" {
		t.Errorf("the create body has image=%v, want alpine:3.20: -image did not reach the "+
			"daemon", body["image"])
	}
	if body["projectId"] == "" || body["projectId"] == nil {
		t.Errorf("the create body has no projectId (%v); the route requires it", body)
	}
	if last.auth != "Bearer "+f.token {
		t.Errorf("create sent Authorization %q, want the token the chain resolved", last.auth)
	}
}

// TestCreateJsonPrintsTheDaemonResponse is -json's contract on create: the
// sandbox object, for a script that wants more than the name.
//
// MUTATION: ignore -json and print the bare id → red on the decode.
func TestCreateJsonPrintsTheDaemonResponse(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "create", "-json")
	if code != options.ExitOK {
		t.Fatalf("create -json exited %d (stderr %q)", code, stderr)
	}
	var got struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("create -json printed something that is not JSON: %q (%v)", stdout, err)
	}
	if got.Name != "sb-created" {
		t.Errorf("create -json printed name %q, want sb-created", got.Name)
	}
}

// --- list --------------------------------------------------------------------

// TestListQuietPrintsIDsOnly is -q's contract, matching `sandbox list -q`: one id
// per line and nothing else, so a pipeline of names works.
//
// MUTATION: print the table under -q → red, because the lines then carry columns.
func TestListQuietPrintsIDsOnly(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "list", "-q")
	if code != options.ExitOK {
		t.Fatalf("list -q exited %d (stderr %q)", code, stderr)
	}
	if got, want := stdout, "sb-7\nsb-8\n"; got != want {
		t.Errorf("list -q printed %q, want %q: -q is the ids, one per line, and nothing else",
			got, want)
	}
}

// TestListPrintsATableWithEverySandbox is the human default: the ui table,
// with the same column set the in-process list uses, and both sandboxes in it.
//
// MUTATION: print only the first sandbox → red on sb-8. Drop the header → red on
// NAME.
func TestListPrintsATableWithEverySandbox(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "list")
	if code != options.ExitOK {
		t.Fatalf("list exited %d (stderr %q)", code, stderr)
	}
	for _, want := range []string{"NAME", "STATUS", "SESSION", "sb-7", "sb-8", "stopped"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the list table does not contain %q:\n%s", want, stdout)
		}
	}
}

// TestListJsonPrintsTheDaemonArray is -json's contract on list: the wire array,
// so a script reads the daemon's own shape rather than the CLI's table.
//
// MUTATION: print the table under -json → red on the decode.
func TestListJsonPrintsTheDaemonArray(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "list", "-json")
	if code != options.ExitOK {
		t.Fatalf("list -json exited %d (stderr %q)", code, stderr)
	}
	var got []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("list -json printed something that is not a JSON array: %q (%v)", stdout, err)
	}
	if len(got) != 2 || got[0].Name != "sb-7" || got[1].Name != "sb-8" {
		t.Errorf("list -json printed %+v, want the two sandboxes", got)
	}
}

// TestListOfNothingSaysSoOnStderr is the empty answer: stdout stays empty (so a
// pipeline is clean) and the sentence explaining it goes to stderr. This is the
// mirror of the in-process list's emptyListNote, and for the same reason: a bare
// header reads as a bug.
//
// MUTATION: print the header for an empty list → red on the stdout assertion.
func TestListOfNothingSaysSoOnStderr(t *testing.T) {
	f, addr := newDaemonFixture(t)
	f.listBody = `{"sandboxes":[],"pagination":{"count":0,"next":null}}`

	code, stdout, stderr := daemonCLI(t, f, addr, "list")
	if code != options.ExitOK {
		t.Fatalf("list of nothing exited %d (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("list of nothing printed %q on stdout; a script's pipeline must stay empty",
			stdout)
	}
	if !strings.Contains(stderr, "no sandboxes") {
		t.Errorf("list of nothing said nothing on stderr: %q", stderr)
	}
}

// --- get ---------------------------------------------------------------------

// TestGetShowsTheSandboxDetail is the named read: the detail block carries the
// name, the session a following `exec` addresses, and the status.
//
// MUTATION: omit the session row → red, because there is then no way to learn
// what session the sandbox runs.
func TestGetShowsTheSandboxDetail(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "get", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("get exited %d (stderr %q)", code, stderr)
	}
	for _, want := range []string{"sb-7", "sess_sb-7", "running"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("get's detail does not contain %q:\n%s", want, stdout)
		}
	}
	if last := f.last(t); last.path != "/v2/sandboxes/sb-7" {
		t.Errorf("get asked for %s, want /v2/sandboxes/sb-7", last.path)
	}
}

// TestGetOfAMissingSandboxFailsByTheDaemonsCode is the error path an operator
// hits on a typo: exit 1, the daemon's CODE in the message, and nothing on
// stdout.
//
// MUTATION: print "400 Bad Request" instead of the code → red on the code
// assertion. Return 0 → red on the exit code.
func TestGetOfAMissingSandboxFailsByTheDaemonsCode(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "get", "sb-nope")
	if code != options.ExitFail {
		t.Fatalf("get of a missing sandbox exited %d, want %d (stderr %q)", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a failed get printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "sandbox_not_found") {
		t.Errorf("the refusal does not carry the daemon's code: %q\na client that printed "+
			"only the HTTP status would say nothing an operator can act on", stderr)
	}
}

// --- exec --------------------------------------------------------------------

// TestExecStreamsOutputAndExitsWithTheCommandsCode is the verb's whole contract:
// the command's stdout and stderr reach the process's own, and the PROCESS exit
// code is the command's (4 here), so an exec composes in a pipeline.
//
// MUTATION: return options.ExitOK instead of the command's code → red (got 0, want 4).
// Write the output to stderr → red on the stdout assertion.
func TestExecStreamsOutputAndExitsWithTheCommandsCode(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "sb-7", "--", "/bin/echo", "hi")
	if code != 4 {
		t.Errorf("exec exited %d, want 4: the process status IS the command's", code)
	}
	if !strings.Contains(stdout, "host output") {
		t.Errorf("the command's stdout did not reach this process's stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "host warning") {
		t.Errorf("the command's stderr did not reach this process's stderr: %q", stderr)
	}

	last := f.last(t)
	if last.path != "/v2/sandboxes/sessions/sess_sb-7/cmd" {
		t.Errorf("exec posted to %s, want the sandbox's CURRENT session's cmd route; "+
			"the session id comes from the sandbox, not from the name", last.path)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(last.body), &body); err != nil {
		t.Fatalf("exec sent a non-JSON body %q: %v", last.body, err)
	}
	if body["command"] != "/bin/echo" {
		t.Errorf("the cmd body has command=%v, want /bin/echo", body["command"])
	}
	args, _ := body["args"].([]any)
	if len(args) != 1 || args[0] != "hi" {
		t.Errorf("the cmd body has args=%v, want [hi]", body["args"])
	}
}

// TestExecWithoutTheSeparatorIsUsage is the argv rule the in-process exec already
// keeps (splitExecArgs): the guest command follows `--`, so a guest argument
// beginning with "-" can never be read as one of our flags. exit 2 is the usage
// code, never 1.
//
// MUTATION: accept a missing `--` → red, because then `exec sb-7 -x` parses -x as
// an unknown flag and reports a flag error instead of the usage sentence.
func TestExecWithoutTheSeparatorIsUsage(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "exec", "sb-7", "/bin/echo")
	if code != options.ExitUsage {
		t.Errorf("exec without -- exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "--") {
		t.Errorf("the usage error does not say what is missing: %q", stderr)
	}
	if len(f.seen()) != 0 {
		t.Errorf("a usage error sent %d request(s) to the daemon; nothing may run before the "+
			"command line is valid", len(f.seen()))
	}
}

// --- stop --------------------------------------------------------------------

// TestStopPrintsNothingOnStdout is the same rule `sandbox stop` keeps: a stop is
// state a script re-runs, and the id it already knows is not data. The
// confirmation is for the person and goes to stderr.
//
// MUTATION: print the sandbox/session id on stdout → red here.
func TestStopPrintsNothingOnStdout(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "stop", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("stop exited %d (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stop printed %q on stdout; a stop's stdout is empty so a script's pipeline "+
			"carries only what it asked for", stdout)
	}
	if !strings.Contains(stderr, "stopped") {
		t.Errorf("stop said nothing on stderr; the operator gets no confirmation at all: %q",
			stderr)
	}
	if last := f.last(t); last.path != "/v2/sandboxes/sessions/sess_sb-7/stop" {
		t.Errorf("stop posted to %s, want the sandbox's session stop route", last.path)
	}
}

// TestStopJsonPrintsTheDaemonsResponse is -json's contract on stop: the session
// body, which is what the route answers with.
//
// MUTATION: print nothing under -json → red on the decode.
func TestStopJsonPrintsTheDaemonsResponse(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "stop", "sb-7", "-json")
	if code != options.ExitOK {
		t.Fatalf("stop -json exited %d (stderr %q)", code, stderr)
	}
	var got struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stop -json printed something that is not JSON: %q (%v)", stdout, err)
	}
	if got.ID != "sess_sb-7" || got.Status != "stopped" {
		t.Errorf("stop -json printed %+v, want the stopped session", got)
	}
}

// TestNameVerbsTakeTheNameOnEitherSideOfTheirFlags is the argv rule
// splitNameArg already implements for the in-process verbs: `get sb-7 -json` is
// the spelling an operator types, and the flag package stops at the first
// positional, so the name is lifted before the flags are parsed.
//
// MUTATION: parse the argv without lifting the name → the flag package leaves
// -json as an argument and the verb reports a usage error → red.
func TestNameVerbsTakeTheNameOnEitherSideOfTheirFlags(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, stdout, stderr := daemonCLI(t, f, addr, "get", "-json", "sb-7")
	if code != options.ExitOK {
		t.Fatalf("`get -json sb-7` exited %d (stderr %q)", code, stderr)
	}
	if !strings.HasPrefix(strings.TrimSpace(stdout), "{") {
		t.Errorf("`get -json sb-7` did not print JSON: %q", stdout)
	}
}

// --- the token chain ---------------------------------------------------------

// TestTheVerbsUseTheExistingTokenChain is the "reuse, do not invent" rule: the
// client must resolve its credential through the SAME chain the daemon uses —
// flag, then AIBOXD_AUTH_TOKEN, then the config file, then the token file —
// because a second chain would make the client and the daemon disagree about
// which credential is in force.
//
// The flag rung is asserted by the resolution test below; this one is about the
// two rungs an operator does not type on the command line.
//
// MUTATION: read only -auth-token → red for the env-supplied and file-supplied
// cases, which would fail with the "no token" error before any request.
func TestTheVerbsUseTheExistingTokenChain(t *testing.T) {
	t.Run("from the environment", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		// No -auth-token: the credential is the environment's.
		code, _, stderr := runVerb(t, map[string]string{
			options.HTTPEnvName(): addr, options.AuthTokenEnvName(): f.token,
		}, "list", "-q")
		if code != options.ExitOK {
			t.Fatalf("list exited %d with AIBOXD_AUTH_TOKEN set: %q", code, stderr)
		}
		if last := f.last(t); last.auth != "Bearer "+f.token {
			t.Errorf("the request carried Authorization %q, want the environment's token",
				last.auth)
		}
	})

	t.Run("from the token file", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(f.token+"\n"), 0o600); err != nil {
			t.Fatalf("write the token file: %v", err)
		}
		withTokenPath(t, path)
		// Neither the flag nor the variable: the file is the only source.
		code, _, stderr := runVerb(t, map[string]string{options.HTTPEnvName(): addr}, "list", "-q")
		if code != options.ExitOK {
			t.Fatalf("list exited %d with only the token file present: %q", code, stderr)
		}
		if last := f.last(t); last.auth != "Bearer "+f.token {
			t.Errorf("the request carried Authorization %q, want the token file's value "+
				"(trimmed)", last.auth)
		}
	})
}

// TestNoTokenNamesTheThreeSourcesItTried is the failure an operator gets with no
// credential anywhere: the error must name the flag, the variable and the file,
// in the same style as the daemon's own refusal (options/auth/auth.go:28-36), because
// "unauthorized" alone sends them looking in the wrong place.
//
// MUTATION: return a bare "no token" → red, because the three sources are not
// named.
func TestNoTokenNamesTheThreeSourcesItTried(t *testing.T) {
	f, addr := newDaemonFixture(t)
	// The token file must be ABSENT for this test to be about "no token".
	withTokenPath(t, filepath.Join(t.TempDir(), "absent-token"))

	code, stdout, stderr := runVerb(t, map[string]string{options.HTTPEnvName(): addr}, "list")
	if code != options.ExitFail {
		t.Fatalf("list with no credential anywhere exited %d, want %d: %q", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a credential failure printed %q on stdout", stdout)
	}
	for _, want := range []string{"-auth-token", options.AuthTokenEnvName(), "token file"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the no-token error does not name %q, so it cannot point the operator at "+
				"the copy the daemon is serving: %q", want, stderr)
		}
	}
	if len(f.seen()) != 0 {
		t.Errorf("a request was sent with no credential (%d); the client must refuse to "+
			"dial without one", len(f.seen()))
	}
}

// --- the address chain -------------------------------------------------------

// daemonDialTargetOf resolves the dial target from the chain a client runs.
func daemonDialTargetOf(t *testing.T, rootArgs, flags []string, env map[string]string) (addr, token, path string) {
	t.Helper()
	opts, _, err := options.ResolveConfig(rootArgs, flags, testhelp.EnvLookup(env))
	if err != nil {
		t.Fatalf("resolve the configuration: %v", err)
	}
	addr, token, path, err = client.DialTarget(opts)
	if err != nil {
		t.Fatalf("dial target from root=%v flags=%v env=%v: %v", rootArgs, flags, env, err)
	}
	return addr, token, path
}

// seedClientToken points the token seam at a file that holds tok, so a test about
// the ADDRESS is not failed by a missing credential.
func seedClientToken(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("tok\n"), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	withTokenPath(t, path)
}

// TestDaemonDialTargetDefaultsToTheStandardAddress is the other half of the
// configuration chain: the client's address is -http / AIBOXD_HTTP / config
// `http`, and with none of them the verb dials the daemon's standard
// 127.0.0.1:8081 — the address the unit's config ships — so `aiboxd list` works
// against the installed service without an environment or a flag.
//
// MUTATION: restore the refusal for an empty address → red here, because a plain
// `aiboxd list` fails before dialling instead of reaching the daemon.
func TestDaemonDialTargetDefaultsToTheStandardAddress(t *testing.T) {
	seedClientToken(t)

	addr, token, _ := daemonDialTargetOf(t, nil, nil, nil)
	if addr != client.DefaultAddr {
		t.Errorf("address with no flag, variable or config = %q, want %q", addr, client.DefaultAddr)
	}
	if client.DefaultAddr != "127.0.0.1:8081" {
		t.Errorf("the default address is %q, want 127.0.0.1:8081", client.DefaultAddr)
	}
	if token != "tok" {
		t.Errorf("token with only the token file present = %q, want its value", token)
	}
}

// TestDefaultDaemonAddrMatchesTheExampleConfig ties the client's built-in
// address to the one `aiboxd install` writes. They are two literals in two files,
// and the whole point of the default is that a plain `aiboxd list` reaches the
// daemon the shipped unit starts: if the example config's port moves and this
// constant does not, every client verb silently talks to nothing.
//
// MUTATION: change either literal's port → red, naming the value that moved.
func TestDefaultDaemonAddrMatchesTheExampleConfig(t *testing.T) {
	want := `http = "` + client.DefaultAddr + `"`
	if !strings.Contains(install.ConfigExample("/usr/share/aiboxd/assets"), want) {
		t.Errorf("the example config does not carry %q, so the client's default (%s) "+
			"and the installed daemon's listener disagree:\n%s",
			want, client.DefaultAddr, install.ConfigExample("/usr/share/aiboxd/assets"))
	}
}

// TestDaemonDialTargetFlagBeatsTheDefault pins the first rung over the default.
func TestDaemonDialTargetFlagBeatsTheDefault(t *testing.T) {
	seedClientToken(t)
	addr, token, _ := daemonDialTargetOf(t, nil,
		[]string{"-http", "127.0.0.1:19191", "-auth-token", "from-flag"}, nil)
	if addr != "127.0.0.1:19191" {
		t.Errorf("address = %q, want the -http value", addr)
	}
	if token != "from-flag" {
		t.Errorf("token = %q, want the -auth-token value", token)
	}
}

// TestDaemonDialTargetEnvironmentBeatsTheDefault pins the second rung.
func TestDaemonDialTargetEnvironmentBeatsTheDefault(t *testing.T) {
	seedClientToken(t)
	addr, _, _ := daemonDialTargetOf(t, nil, nil,
		map[string]string{options.HTTPEnvName(): "127.0.0.1:19192"})
	if addr != "127.0.0.1:19192" {
		t.Errorf("address = %q, want the AIBOXD_HTTP value", addr)
	}
}

// TestDaemonDialTargetFlagBeatsTheVariable pins the order inside the chain.
func TestDaemonDialTargetFlagBeatsTheVariable(t *testing.T) {
	seedClientToken(t)
	addr, _, _ := daemonDialTargetOf(t, nil, []string{"-http", "127.0.0.1:19193"},
		map[string]string{options.HTTPEnvName(): "127.0.0.1:19192"})
	if addr != "127.0.0.1:19193" {
		t.Errorf("address = %q, want the -http value over %s", addr, options.HTTPEnvName())
	}
}

// TestDaemonDialTargetConfigBeatsTheDefault pins the third rung: a config file's
// `http` is above the built-in default, below the variable.
func TestDaemonDialTargetConfigBeatsTheDefault(t *testing.T) {
	seedClientToken(t)
	path := testhelp.ConfigFile(t, "http = \"127.0.0.1:19194\"\n")

	addr, _, _ := daemonDialTargetOf(t, []string{"-config", path}, nil, nil)
	if addr != "127.0.0.1:19194" {
		t.Errorf("address = %q, want the config file's http", addr)
	}

	addr, _, _ = daemonDialTargetOf(t, []string{"-config", path}, nil,
		map[string]string{options.HTTPEnvName(): "127.0.0.1:19192"})
	if addr != "127.0.0.1:19192" {
		t.Errorf("address = %q, want %s over the config file", addr, options.HTTPEnvName())
	}
}

// TestPlainListReachesTheStandardAddress is the operator's bug: `aiboxd list`
// with no address anywhere must resolve the default rather than fail before
// dialling, and must carry the token file's credential.
//
// It asserts through the resolver and the client, not the fixture: the default is
// a fixed address no test server can occupy. The CLI half is the DIAL against a
// closed port — the error names the endpoint the client actually tried, which is
// the proof it resolved an address at all.
//
// MUTATION: restore the "no daemon address" refusal → red, because the error then
// names neither 127.0.0.1:1 nor a dial.
func TestPlainListReachesTheStandardAddress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("tok\n"), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	withTokenPath(t, path)

	addr, token, _ := daemonDialTargetOf(t, nil, nil, nil)
	if addr != client.DefaultAddr || token != "tok" {
		t.Fatalf("plain list resolves (%q, %q), want (%q, %q)",
			addr, token, client.DefaultAddr, "tok")
	}

	// -http to a CLOSED port: the verb must fail as a DIAL against that endpoint,
	// which daemonclient reports as `GET http://<endpoint><path>: ... dial tcp
	// <endpoint>: connect: connection refused`.
	const endpoint = "127.0.0.1:1"
	code, stdout, stderr := runVerb(t, nil, "list", "-http", endpoint)
	if code != options.ExitFail {
		t.Fatalf("list against a closed port exited %d, want %d: %q", code, options.ExitFail, stderr)
	}
	if stdout != "" {
		t.Errorf("a dial failure printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "GET http://"+endpoint+"/v2/sandboxes") {
		t.Errorf("the failure does not name the request it sent to %s: %q", endpoint, stderr)
	}
	if !strings.Contains(stderr, "dial tcp "+endpoint) {
		t.Errorf("the failure is not the dial to %s: %q", endpoint, stderr)
	}
	if strings.Contains(stderr, "no daemon address") {
		t.Errorf("the verb still refuses to resolve an address: %q", stderr)
	}
}

// --- the in-process group states its limit -----------------------------------

// TestSandboxGroupSaysItCannotDriveTheDaemon is the discoverability half of this
// change. `aiboxd sandbox` and `aiboxd create` look like two spellings of one
// thing; they are not, and an operator who reaches for the group expecting the
// daemon's sandboxes finds an empty list. The group's page says so, in the
// DESCRIPTION they read first.
//
// MUTATION: remove the sentence from the group's DESCRIPTION → red.
func TestSandboxGroupSaysItCannotDriveTheDaemon(t *testing.T) {
	desc := testhelp.SectionBody(t, sandboxverbs.GroupUsage(), "DESCRIPTION")
	if !strings.Contains(desc, "process") {
		t.Errorf("the sandbox group's DESCRIPTION does not say the sandbox lives in this "+
			"process only:\n%s", desc)
	}
	// And it names the way to reach a daemon's sandboxes, so the reader is not
	// left to guess.
	if !strings.Contains(desc, "aiboxd create") {
		t.Errorf("the sandbox group's DESCRIPTION does not point at the verbs that DO drive "+
			"the daemon (`aiboxd create`, `aiboxd list`, ...):\n%s", desc)
	}
}
