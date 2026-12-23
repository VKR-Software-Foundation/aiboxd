package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The CLI half of create-time env: -env KEY=VALUE is repeatable, the body
// carries an `env` OBJECT (the daemon's createRequest.Env is map[string]string),
// and the flag is refused before any request when malformed.

func createEnvBody(t *testing.T, raw string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("create sent a non-JSON body %q: %v", raw, err)
	}
	return body
}

func envObject(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	env, ok := body["env"].(map[string]any)
	if !ok {
		t.Fatalf("the create body has no env object: %v", body)
	}
	return env
}

// TestCreateEnvFlagSendsBothVariables: two -env flags reach the body as two
// entries of the env object, and a value containing '=' and ',' survives intact.
func TestCreateEnvFlagSendsBothVariables(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create",
		"-image", "alpine:3.20",
		"-env", "FOO=bar",
		"-env", "URL=http://x?a=b,c")
	if code != options.ExitOK {
		t.Fatalf("create -env exited %d (stderr %q)", code, stderr)
	}
	last := f.last(t)
	if last.method != http.MethodPost || last.path != "/v3/sandboxes" {
		t.Fatalf("create sent %s %s, want POST /v3/sandboxes", last.method, last.path)
	}
	env := envObject(t, createEnvBody(t, last.body))
	if len(env) != 2 {
		t.Fatalf("env = %v, want two entries", env)
	}
	if env["FOO"] != "bar" {
		t.Errorf("env.FOO = %v, want bar", env["FOO"])
	}
	if env["URL"] != "http://x?a=b,c" {
		t.Errorf("env.URL = %v, want the full value with '=' and ',' intact", env["URL"])
	}
}

// TestCreateEnvRepeatedKeyLastWins: repeating the same KEY keeps the LAST value.
func TestCreateEnvRepeatedKeyLastWins(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create",
		"-env", "FOO=first", "-env", "FOO=second")
	if code != options.ExitOK {
		t.Fatalf("create -env exited %d (stderr %q)", code, stderr)
	}
	env := envObject(t, createEnvBody(t, f.last(t).body))
	if env["FOO"] != "second" {
		t.Errorf("env.FOO = %v, want second (last wins)", env["FOO"])
	}
	if len(env) != 1 {
		t.Errorf("env = %v, want one entry", env)
	}
}

// TestCreateEnvRejectsMalformedEntry: no '=' and an empty key are usage errors
// (exit 2) refused BEFORE any request.
func TestCreateEnvRejectsMalformedEntry(t *testing.T) {
	cases := []struct {
		name string
		arg  string
	}{
		{name: "no equals", arg: "FOO"},
		{name: "empty key", arg: "=bar"},
		{name: "space in key", arg: "A B=bar"},
		{name: "tab in key", arg: "A\tB=bar"},
		{name: "newline in key", arg: "A\nB=bar"},
		{name: "NUL in key", arg: "A\x00B=bar"},
		{name: "dash in key", arg: "A-B=bar"},
		{name: "leading digit", arg: "1A=bar"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)

			code, stdout, stderr := daemonCLI(t, f, addr, "create", "-env", tc.arg)
			if code != options.ExitUsage {
				t.Errorf("create -env %q exited %d, want %d (usage): %q",
					tc.arg, code, options.ExitUsage, stderr)
			}
			if stdout != "" {
				t.Errorf("a usage error printed %q on stdout", stdout)
			}
			if !strings.Contains(stderr, "env") {
				t.Errorf("the usage error does not name -env: %q", stderr)
			}
			if seen := f.seen(); len(seen) != 0 {
				t.Errorf("a malformed -env sent %d request(s) to the daemon; nothing may "+
					"be created before the command line is valid", len(seen))
			}
		})
	}
}

// TestCreateEnvValueMayContainEqualsSpacesAndNewlines: only the KEY is
// validated; the value is everything after the FIRST '=', so '=', spaces and
// newlines survive into the body unchanged.
func TestCreateEnvValueMayContainEqualsSpacesAndNewlines(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create",
		"-env", "A=B=c",
		"-env", "SPACED=hello world",
		"-env", "MULTI=line1\nline2")
	if code != options.ExitOK {
		t.Fatalf("create -env exited %d (stderr %q)", code, stderr)
	}
	env := envObject(t, createEnvBody(t, f.last(t).body))
	if env["A"] != "B=c" {
		t.Errorf("env.A = %v, want B=c (first '=' splits, the rest is the value)", env["A"])
	}
	if env["SPACED"] != "hello world" {
		t.Errorf("env.SPACED = %v, want hello world", env["SPACED"])
	}
	if env["MULTI"] != "line1\nline2" {
		t.Errorf("env.MULTI = %v, want the newline preserved", env["MULTI"])
	}
}

// TestCreateEnvEmptyValueIsSent: KEY= is legal — an unset-but-present variable.
func TestCreateEnvEmptyValueIsSent(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create", "-env", "FOO=")
	if code != options.ExitOK {
		t.Fatalf("create -env FOO= exited %d (stderr %q)", code, stderr)
	}
	env := envObject(t, createEnvBody(t, f.last(t).body))
	val, ok := env["FOO"]
	if !ok {
		t.Fatalf("env = %v, want FOO present", env)
	}
	if val != "" {
		t.Errorf("env.FOO = %v, want the empty string", val)
	}
}

// TestCreateWithNoEnvOmitsTheField: no -env means the body carries NO env key
// at all (not {}), so the daemon's default path is unchanged.
func TestCreateWithNoEnvOmitsTheField(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "create")
	if code != options.ExitOK {
		t.Fatalf("bare create exited %d (stderr %q)", code, stderr)
	}
	last := f.last(t)
	body := createEnvBody(t, last.body)
	if _, has := body["env"]; has {
		t.Errorf("the create body carries env=%v with no -env given; it must be absent: %s",
			body["env"], last.body)
	}
}

// TestSandboxCreateEnvParity: `aiboxd sandbox create -env ...` sends the same
// env object as the top-level spelling.
func TestSandboxCreateEnvParity(t *testing.T) {
	f, addr := newDaemonFixture(t)

	code, _, stderr := daemonCLI(t, f, addr, "sandbox", "create",
		"-image", "alpine:3.20", "-env", "FOO=bar", "-env", "BAZ=qux")
	if code != options.ExitOK {
		t.Fatalf("sandbox create -env exited %d (stderr %q)", code, stderr)
	}
	env := envObject(t, createEnvBody(t, f.last(t).body))
	if env["FOO"] != "bar" || env["BAZ"] != "qux" || len(env) != 2 {
		t.Errorf("env = %v, want FOO=bar and BAZ=qux", env)
	}
}

// TestCreateHelpDocumentsEnvFlag: -env is on create's page with an example, and
// on the sandbox group's create page.
func TestCreateHelpDocumentsEnvFlag(t *testing.T) {
	for _, verb := range []string{"create", "sandbox create"} {
		page := help.VerbUsage(verb)
		if !strings.Contains(page, "-env") {
			t.Errorf("%s -h does not document -env:\n%s", verb, page)
		}
		if !strings.Contains(page, "-env FOO=bar") {
			t.Errorf("%s -h does not show a realistic -env example:\n%s", verb, page)
		}
	}
}
