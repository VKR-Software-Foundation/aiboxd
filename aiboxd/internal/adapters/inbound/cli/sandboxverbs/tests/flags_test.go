package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svflags "aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
	svhelp "aiboxd/internal/adapters/inbound/cli/sandboxverbs/help"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
)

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
		{"sandbox-dev", "exec", "-dns=not-an-ip", "sb-1", "--", "/bin/true"},
		{"sandbox-dev", "-dns=not-an-ip", "exec", "sb-1", "--", "/bin/true"},
		{"sandbox-dev", "exec", "-dns", "not-an-ip", "sb-1", "--", "/bin/true"},
		{"sandbox-dev", "get", "sb-1", "-dns", "not-an-ip"},
		{"sandbox-dev", "stop", "-dns", "not-an-ip", "sb-1"},
	} {
		code, _, stderr := runSandbox(t, argv...)
		if !strings.Contains(stderr, "not-an-ip") {
			t.Errorf("`aiboxd %s` exited %d without reporting the bad -dns: %q\n"+
				"the flag was parsed into a set nobody reads, or its value was taken as the name",
				strings.Join(argv, " "), code, stderr)
		}
	}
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
	fs, o := svflags.GroupFlagSet()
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
	group := testhelp.SectionBody(t, root.GroupUsage(), "GLOBAL OPTIONS")
	for _, flag := range []string{"-backend", "-config"} {
		if !strings.Contains(group, flag) {
			t.Errorf("the group page's GLOBAL OPTIONS does not document %s:\n%s", flag, group)
		}
	}

	createOpts := testhelp.SectionBody(t, svhelp.VerbUsage("create"), "OPTIONS")
	for _, flag := range []string{"-image", "-memory", "-vcpus"} {
		if !strings.Contains(createOpts, flag) {
			t.Errorf("create -h's OPTIONS does not document %s:\n%s", flag, createOpts)
		}
	}

	// No verb page but create may document create's three. This is the leak the
	// rule exists to catch: a create-only flag that reaches every page means it
	// was registered on the GROUP, where it would also parse for every verb.
	for _, name := range root.VerbNames() {
		if name == "create" {
			continue
		}
		page := svhelp.VerbUsage(name)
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
		for _, name := range root.VerbNames() {
			if opts := testhelp.SectionBody(t, svhelp.VerbUsage(name), "OPTIONS"); documentsFlag(opts, flag) {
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
	for _, name := range root.VerbNames() {
		if svflags.VerbFlagSet(name).Lookup(options.JSONFlagName) != nil {
			jsonVerbs[name] = true
		}
	}
	if !jsonVerbs["create"] || !jsonVerbs["list"] || !jsonVerbs["get"] {
		t.Fatalf("create, list and get are the verbs that take -json; the table says %v", jsonVerbs)
	}

	for _, name := range root.VerbNames() {
		opts := testhelp.SectionBody(t, svhelp.VerbUsage(name), "OPTIONS")
		if got, want := documentsFlag(opts, "-"+options.JSONFlagName), jsonVerbs[name]; got != want {
			t.Errorf("`sandbox %s -h` documents -%s = %v, want %v:\n%s",
				name, options.JSONFlagName, got, want, opts)
		}
	}

	// And the flag is not the GROUP's: `sandbox -json list` is not a spelling
	// this command accepts, so the group page must not offer it.
	if documentsFlag(testhelp.SectionBody(t, root.GroupUsage(), "GLOBAL OPTIONS"), "-"+options.JSONFlagName) {
		t.Errorf("the group page documents -%s, which is a verb's flag", options.JSONFlagName)
	}
}

// --- the configuration the group reads ------------------------------------

// TestSandboxReadsTheConfigFile is H1: `-config` is a SETTING, not decoration.
// A file whose only key is an invalid backend must be REFUSED, from either
// position, because the group resolves its configuration through the same chain
// the daemon does.
//
// BOTH SPELLINGS ARE ASSERTED. `aiboxd -config X sandbox-dev list` splits the path
// into the ROOT's argv; `aiboxd sandbox-dev -config X list` leaves it for the group.
// The defect this pins is a group that registered -config and never read it: the
// operator's file was then ignored and the run succeeded, which is worse than
// refusing, because it silently ran a different configuration from the one they
// wrote.
//
// MUTATION: drop the resolveConfig call from the group's dispatch (route the
// group's flags through a fresh flag set, as `svinvoke.New` used to) ->
// red on both subtests, because `backend = "nope"` is accepted. Read the root's
// path but never pass it to resolveConfig -> red on the group spelling.
func TestSandboxReadsTheConfigFile(t *testing.T) {
	path := testhelp.ConfigFile(t, "backend = \"nope\"\n")
	// -config is the ROOT's flag, and SplitRootConfig is what moves it to where
	// the one config reader looks: it is exported for exactly this. Both
	// spellings must therefore reach the group with the SAME argv.
	for name, argv := range map[string][]string{
		"root position":  {"-config", path, "sandbox-dev", "list"},
		"group position": {"sandbox-dev", "-config", path, "list"},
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
// wording -> red, because the group's SYNTAX (and SplitArgs) accept the
// flag after the group name and before the verb.
func TestSandboxConfigFlagIsDocumentedInTheRightPlaces(t *testing.T) {
	rootPage := testhelp.SectionBody(t, testhelp.RootHelp(t), "GLOBAL OPTIONS")
	if !documentsFlag(rootPage, "-config") {
		t.Fatalf("the root page does not document -config:\n%s", rootPage)
	}

	group := testhelp.SectionBody(t, root.GroupUsage(), "GLOBAL OPTIONS")
	if !documentsFlag(group, "-config") {
		t.Fatalf("the group page does not document -config:\n%s", group)
	}
	for _, line := range strings.Split(group, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "-config") {
			continue
		}
		if strings.Contains(line, "precedes") {
			t.Errorf("the group page's -config claims a position the parser does not enforce; "+
				"`sandbox-dev -config X list` is accepted, so the sentence describes the root's "+
				"argv and not this one: %q", line)
		}
	}
}
