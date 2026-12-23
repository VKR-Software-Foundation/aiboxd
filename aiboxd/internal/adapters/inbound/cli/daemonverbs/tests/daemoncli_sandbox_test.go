package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// This file pins the `sandbox` management group: the daemon-driving verbs under
// one command, with the top-level verbs' bodies and per-verb pages.

// TestSandboxGroupPageAndVerbPages pins the group's shape: the group page lists
// every verb in order, shows only connection flags as GLOBAL OPTIONS, and points
// at sandbox-dev for the in-process group; verb pages carry the verb's own
// flags and name the sandbox path.
//
// MUTATION: drop a verb from the group page → red. Use flags.FlagSet for a verb
// page → red on -backend. Print a bare `aiboxd sandbox ls` NAME → red.
func TestSandboxGroupPageAndVerbPages(t *testing.T) {
	f, addr := newDaemonFixture(t)

	t.Run("the group page", func(t *testing.T) {
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-h")
		if code != options.ExitOK {
			t.Fatalf("sandbox -h exited %d, want 0 (stderr %q)", code, stderr)
		}
		if stderr != "" {
			t.Errorf("sandbox -h wrote to stderr: %q", stderr)
		}
		if !strings.HasPrefix(stdout, "NAME\n") {
			t.Errorf("sandbox -h does not start with a NAME section: %q", testhelp.FirstLine(stdout))
		}
		if !strings.Contains(stdout, "aiboxd sandbox - ") {
			t.Errorf("sandbox -h NAME does not name aiboxd sandbox:\n%s", stdout)
		}
		if !strings.Contains(stdout, daemonverbs.SandboxGroupSummary()) {
			t.Errorf("sandbox -h does not carry SandboxGroupSummary():\n%s", stdout)
		}
		cmds := testhelp.SectionBody(t, stdout, "COMMANDS")
		last := -1
		for _, verb := range []string{"create", "ls", "inspect", "exec", "logs", "start", "stop", "delete", "stdin", "help"} {
			idx := strings.Index(cmds, " "+verb+" ")
			if idx < 0 {
				t.Errorf("sandbox -h COMMANDS does not list %q:\n%s", verb, cmds)
				continue
			}
			if idx <= last {
				t.Errorf("sandbox -h lists %q out of order:\n%s", verb, cmds)
			}
			last = idx
		}
		desc := testhelp.SectionBody(t, stdout, "DESCRIPTION")
		if !strings.Contains(desc, "daemon") {
			t.Errorf("sandbox -h DESCRIPTION does not say it drives a running daemon:\n%s", desc)
		}
		if !strings.Contains(desc, "sandbox-dev") {
			t.Errorf("sandbox -h DESCRIPTION does not distinguish the in-process sandbox-dev group:\n%s", desc)
		}
		global := testhelp.SectionBody(t, stdout, "GLOBAL OPTIONS")
		for _, name := range pageConnectionFlags {
			if !strings.Contains(global, "-"+name) {
				t.Errorf("sandbox -h GLOBAL OPTIONS does not document -%s:\n%s", name, global)
			}
		}
		for _, name := range []string{"backend", "dns", "image", "q"} {
			if strings.Contains(global, "-"+name) {
				t.Errorf("sandbox -h GLOBAL OPTIONS documents -%s:\n%s", name, global)
			}
		}
		if strings.TrimSpace(testhelp.SectionBody(t, stdout, "EXIT STATUS")) == "" {
			t.Errorf("sandbox -h has an empty EXIT STATUS block:\n%s", stdout)
		}
	})

	t.Run("a verb page", func(t *testing.T) {
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "ls", "-h")
		if code != options.ExitOK {
			t.Fatalf("sandbox ls -h exited %d, want 0 (stderr %q)", code, stderr)
		}
		if got, want := testhelp.SectionBody(t, stdout, "NAME"), "aiboxd sandbox ls"; !strings.Contains(got, want) {
			t.Errorf("sandbox ls -h NAME = %q, want %q", got, want)
		}
		options := testhelp.SectionBody(t, stdout, "OPTIONS")
		for _, name := range []string{"q", "json", "http", "config"} {
			if !strings.Contains(options, "-"+name) {
				t.Errorf("sandbox ls -h OPTIONS does not document -%s:\n%s", name, options)
			}
		}
		for _, name := range []string{"backend", "dns", "chroot-base"} {
			if strings.Contains(options, "-"+name) {
				t.Errorf("sandbox ls -h OPTIONS documents daemon-only -%s:\n%s", name, options)
			}
		}
	})

	t.Run("help verb prints the verb page", func(t *testing.T) {
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "help", "inspect")
		if code != options.ExitOK {
			t.Fatalf("sandbox help inspect exited %d, want 0 (stderr %q)", code, stderr)
		}
		if got, want := testhelp.SectionBody(t, stdout, "NAME"), "aiboxd sandbox inspect"; !strings.Contains(got, want) {
			t.Errorf("sandbox help inspect NAME = %q, want %q", got, want)
		}
	})

	t.Run("root help before the group reaches the verb", func(t *testing.T) {
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-h", "ls")
		if code != options.ExitOK {
			t.Fatalf("sandbox -h ls exited %d, want 0 (stderr %q)", code, stderr)
		}
		if got, want := testhelp.SectionBody(t, stdout, "NAME"), "aiboxd sandbox ls"; !strings.Contains(got, want) {
			t.Errorf("sandbox -h ls NAME = %q, want %q", got, want)
		}
	})
}

// TestSandboxGroupDispatchesManagementVerbs: each group verb reaches the same
// body and wire route as its top-level counterpart.
//
// MUTATION: dispatch `inspect` to get's args without the sandbox prefix → the
// page/usage tests fail; drop a case from CmdWithStdin → red here.
func TestSandboxGroupDispatchesManagementVerbs(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "create", "-image=alpine:3.20")
		if code != options.ExitOK {
			t.Fatalf("sandbox create exited %d (stderr %q)", code, stderr)
		}
		if got, want := stdout, "sb-created\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
		if last := f.last(t); last.method != "POST" || last.path != "/v3/sandboxes" {
			t.Errorf("sandbox create sent %s %s, want POST /v3/sandboxes", last.method, last.path)
		}
	})

	t.Run("ls", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "ls", "-q")
		if code != options.ExitOK {
			t.Fatalf("sandbox ls exited %d (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "sb-7") || !strings.Contains(stdout, "sb-8") {
			t.Errorf("sandbox ls -q stdout = %q, want both ids", stdout)
		}
	})

	t.Run("inspect", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "inspect", "-json", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("sandbox inspect exited %d (stderr %q)", code, stderr)
		}
		if !strings.HasPrefix(strings.TrimSpace(stdout), "{") || !strings.Contains(stdout, "sb-7") {
			t.Errorf("sandbox inspect -json stdout = %q", stdout)
		}
	})

	t.Run("exec", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "exec", "-detach", "sb-7", "--", "/bin/echo", "hi")
		if code != options.ExitOK {
			t.Fatalf("sandbox exec exited %d (stderr %q)", code, stderr)
		}
		if got, want := stdout, "cmd_1\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
	})

	t.Run("logs", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "logs", "sb-7", "cmd_1")
		if code != options.ExitOK {
			t.Fatalf("sandbox logs exited %d (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "replayed out") {
			t.Errorf("sandbox logs stdout = %q", stdout)
		}
	})

	t.Run("start", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "start", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("sandbox start exited %d (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "sess_sb-7") {
			t.Errorf("sandbox start stdout = %q, want the session id", stdout)
		}
	})

	t.Run("stop", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "stop", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("sandbox stop exited %d (stderr %q)", code, stderr)
		}
		if stdout != "" {
			t.Errorf("sandbox stop stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "stopped") {
			t.Errorf("sandbox stop stderr = %q", stderr)
		}
	})

	t.Run("stdin", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, _, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader("hello"),
			"sandbox", "stdin", "sb-7", "cmd_1")
		if code != options.ExitOK {
			t.Fatalf("sandbox stdin exited %d (stderr %q)", code, stderr)
		}
		if f.stdinWritten != 5 {
			t.Errorf("sandbox stdin wrote %d bytes, want 5", f.stdinWritten)
		}
		if !strings.Contains(stderr, "wrote 5 bytes") {
			t.Errorf("sandbox stdin stderr = %q", stderr)
		}
	})
}

// TestSandboxGroupAliases: list/ps are ls, and get is inspect.
//
// MUTATION: drop the alias table → red, because list/ps/get become unknown
// verbs.
func TestSandboxGroupAliases(t *testing.T) {
	for _, alias := range []string{"list", "ps"} {
		t.Run(alias, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", alias, "-q")
			if code != options.ExitOK {
				t.Fatalf("sandbox %s exited %d (stderr %q)", alias, code, stderr)
			}
			if !strings.Contains(stdout, "sb-7") {
				t.Errorf("sandbox %s -q stdout = %q", alias, stdout)
			}
		})
	}
	t.Run("get", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "get", "sb-7")
		if code != options.ExitOK {
			t.Fatalf("sandbox get exited %d (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "sb-7") {
			t.Errorf("sandbox get stdout = %q", stdout)
		}
	})
	t.Run("alias page canonicalizes", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "list", "-h")
		if code != options.ExitOK {
			t.Fatalf("sandbox list -h exited %d (stderr %q)", code, stderr)
		}
		if got, want := testhelp.SectionBody(t, stdout, "NAME"), "aiboxd sandbox ls"; !strings.Contains(got, want) {
			t.Errorf("sandbox list -h NAME = %q, want %q", got, want)
		}
	})
}

// TestSandboxGroupUnknownVerbIsUsage: an unknown verb is exit 2, names the
// verb, and sends nothing.
func TestSandboxGroupUnknownVerbIsUsage(t *testing.T) {
	f, addr := newDaemonFixture(t)
	before := len(f.seen())
	code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "wat")
	if code != options.ExitUsage {
		t.Fatalf("sandbox wat exited %d, want %d: %q", code, options.ExitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("sandbox wat printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "wat") {
		t.Errorf("the refusal does not name the unknown verb: %q", stderr)
	}
	if got := len(f.seen()); got != before {
		t.Errorf("sandbox wat sent %d request(s)", got-before)
	}
}

// TestSandboxGroupFlagsBeforeVerb: group flags may sit before the verb.
func TestSandboxGroupFlagsBeforeVerb(t *testing.T) {
	f, addr := newDaemonFixture(t)
	testhelp.ClearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	t.Setenv(options.AuthTokenEnvName(), f.token)
	var out, errb bytes.Buffer
	code := daemonverbs.SandboxCmd([]string{"-config", "", "-http", addr, "ls", "-q"}, nil, &out, &errb)
	if code != options.ExitOK {
		t.Fatalf("sandbox -http X ls exited %d (stderr %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), "sb-7") {
		t.Errorf("sandbox -http X ls -q stdout = %q", out.String())
	}
}

// TestSandboxGroupVerbFlagsBeforeVerb pins the splitter's union flag set: a
// verb's own flag written BEFORE the verb must be recognised as that verb's
// flag rather than consuming the verb as its value.
//
// MUTATION: return flags.FlagSet("sandbox create") from sandboxSplitFlagSet ->
// red on -q, -detach, -stdin and -no-close, which create does not bind.
func TestSandboxGroupVerbFlagsBeforeVerb(t *testing.T) {
	t.Run("q before ls", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-q", "ls")
		if code != options.ExitOK {
			t.Fatalf("sandbox -q ls exited %d (stderr %q)", code, stderr)
		}
		if !strings.Contains(stdout, "sb-7") || !strings.Contains(stdout, "sb-8") {
			t.Errorf("sandbox -q ls stdout = %q, want both ids", stdout)
		}
		if strings.Contains(stdout, "STATUS") {
			t.Errorf("sandbox -q ls printed the table header, so -q was not applied before the verb:\n%s", stdout)
		}
	})

	t.Run("json before ls", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-json", "ls")
		if code != options.ExitOK {
			t.Fatalf("sandbox -json ls exited %d (stderr %q)", code, stderr)
		}
		if !strings.HasPrefix(strings.TrimSpace(stdout), "[") || !strings.Contains(stdout, "sb-7") {
			t.Errorf("sandbox -json ls stdout = %q, want a JSON array", stdout)
		}
	})

	t.Run("detach before exec", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-detach", "exec", "sb-7", "--", "/bin/echo", "hi")
		if code != options.ExitOK {
			t.Fatalf("sandbox -detach exec exited %d (stderr %q)", code, stderr)
		}
		if got, want := stdout, "cmd_1\n"; got != want {
			t.Errorf("sandbox -detach exec stdout = %q, want %q", got, want)
		}
	})

	t.Run("stdin before exec", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-stdin", "exec", "-detach", "sb-7", "--", "cat")
		if code != options.ExitOK {
			t.Fatalf("sandbox -stdin exec -detach exited %d (stderr %q)", code, stderr)
		}
		if got, want := stdout, "cmd_1\n"; got != want {
			t.Errorf("sandbox -stdin exec -detach stdout = %q, want %q", got, want)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(f.last(t).body), &body); err != nil {
			t.Fatalf("sandbox -stdin exec -detach sent a non-JSON body: %v", err)
		}
		if body["attachStdin"] != true {
			t.Errorf("sandbox -stdin exec -detach attachStdin = %v, want true", body["attachStdin"])
		}
	})

	t.Run("stdin without detach is dispatched to exec", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "-stdin", "exec", "sb-7", "--", "cat")
		if code != options.ExitUsage {
			t.Fatalf("sandbox -stdin exec without -detach exited %d, want %d (stderr %q)",
				code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("usage error printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "-detach") || strings.Contains(stderr, "no such sandbox verb") ||
			strings.Contains(stderr, "flag provided but not defined") {
			t.Errorf("sandbox -stdin exec was not dispatched to exec: %q", stderr)
		}
	})

	t.Run("no-close before stdin", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, _, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader("hello"),
			"sandbox", "-no-close", "stdin", "sb-7", "cmd_1")
		if code != options.ExitOK {
			t.Fatalf("sandbox -no-close stdin exited %d (stderr %q)", code, stderr)
		}
		if f.stdinWritten != 5 {
			t.Errorf("sandbox -no-close stdin wrote %d bytes, want 5", f.stdinWritten)
		}
		if f.stdinClosed {
			t.Errorf("sandbox -no-close stdin closed the pipe, so -no-close was not applied")
		}
	})
}

// TestSandboxGroupHelpVerbHasItsOwnPage pins the `sandbox help` DocFor entry:
// `sandbox help help` must render the help verb's own page rather than falling
// back to another verb's description, and every sandbox verb must have a DocFor
// entry under its group key.
//
// MUTATION: delete "sandbox help" from help.DocFor -> red here, because the
// fallback renders get's description under the help verb's name.
func TestSandboxGroupHelpVerbHasItsOwnPage(t *testing.T) {
	for _, verb := range []string{"create", "ls", "inspect", "exec", "logs", "start", "stop", "delete", "stdin", "help"} {
		if _, ok := help.DocFor["sandbox "+verb]; !ok {
			t.Errorf("%q is dispatched by the sandbox group but has no help.DocFor entry", "sandbox "+verb)
		}
	}

	f, addr := newDaemonFixture(t)
	code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "help", "help")
	if code != options.ExitOK {
		t.Fatalf("sandbox help help exited %d, want 0 (stderr %q)", code, stderr)
	}
	if got, want := testhelp.SectionBody(t, stdout, "NAME"), "aiboxd sandbox help"; !strings.Contains(got, want) {
		t.Errorf("sandbox help help NAME = %q, want %q", got, want)
	}
	desc := testhelp.SectionBody(t, stdout, "DESCRIPTION")
	if !strings.Contains(desc, "group") || !strings.Contains(desc, "verb") {
		t.Errorf("sandbox help help DESCRIPTION = %q, want the group/verb page description", desc)
	}
	examples := testhelp.SectionBody(t, stdout, "EXAMPLES")
	for _, want := range []string{"aiboxd sandbox help", "aiboxd sandbox help ls"} {
		if !strings.Contains(examples, want) {
			t.Errorf("sandbox help help EXAMPLES missing %q:\n%s", want, examples)
		}
	}
}

// TestSandboxGroupHelpVerbAcceptsVerbFlags pins that `sandbox help VERB` parses
// with VERB's own flags, so a flag written beside the help request is accepted
// rather than refused as undefined.
func TestSandboxGroupHelpVerbAcceptsVerbFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		page string
	}{
		{"ls quiet", []string{"sandbox", "help", "ls", "-q"}, "aiboxd sandbox ls"},
		{"list alias quiet", []string{"sandbox", "help", "list", "-q"}, "aiboxd sandbox ls"},
		{"create image", []string{"sandbox", "help", "create", "-image", "alpine:3.20"}, "aiboxd sandbox create"},
		{"exec detach", []string{"sandbox", "help", "exec", "-detach"}, "aiboxd sandbox exec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			code, stdout, stderr := daemonCLI(t, f, addr, tc.args...)
			if code != options.ExitOK {
				t.Fatalf("%v exited %d, want 0 (stderr %q)", tc.args, code, stderr)
			}
			if !strings.Contains(stdout, tc.page) {
				t.Errorf("%v did not print %q's page:\n%s", tc.args, tc.page, stdout)
			}
			if stderr != "" {
				t.Errorf("%v wrote to stderr: %q", tc.args, stderr)
			}
		})
	}

	t.Run("unknown verb stays usage", func(t *testing.T) {
		f, addr := newDaemonFixture(t)
		code, stdout, stderr := daemonCLI(t, f, addr, "sandbox", "help", "wat")
		if code != options.ExitUsage {
			t.Fatalf("sandbox help wat exited %d, want %d (stderr %q)", code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("sandbox help wat printed %q on stdout", stdout)
		}
		if !strings.Contains(stderr, "no such sandbox verb") {
			t.Errorf("sandbox help wat stderr = %q, want no such sandbox verb", stderr)
		}
	})
}

// TestSandboxVerbDiscoversInstalledConfig: the group's verbs inherit the
// client's config discovery through SandboxCmd's production wiring.
func TestSandboxVerbDiscoversInstalledConfig(t *testing.T) {
	f, addr := newDaemonFixture(t)
	path := testhelp.ConfigFile(t, "http = \""+addr+"\"\nauth-token = \""+f.token+"\"\n")
	testhelp.ClearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))

	var out, errb bytes.Buffer
	code := daemonverbs.SandboxCmd([]string{"-config", path, "ls", "-q"}, nil, &out, &errb)
	if code != options.ExitOK {
		t.Fatalf("sandbox ls with config file exited %d (stderr %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), "sb-7") {
		t.Errorf("sandbox ls -q stdout = %q, want the fixture's sandbox id", out.String())
	}
	if last := f.last(t); last.auth != "Bearer "+f.token {
		t.Errorf("request Authorization = %q, want the config file's token", last.auth)
	}
}
