package tests

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/configcmd"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
)

// This file pins `aiboxd config`: validate a config file and print the values it
// PARSED, without applying the environment, the run flags, or any host read.
//
// Every test calls configcmd.Run/configcmd.Usage DIRECTLY rather than through the
// root dispatcher: the dispatch-table registration of `config` is a separate step,
// so these tests must not depend on it. The two -config positions the root
// dispatcher produces both reach configcmd.Run as the same root argv, which
// options.SplitRootConfig then consumes.

// runConfigCmd calls configcmd.Run with the daemon's environment cleared, so a
// variable left in the runner's environment cannot decide the outcome of a test
// that is about the file alone.
func runConfigCmd(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	testhelp.ClearDaemonEnv(t)
	for name, value := range env {
		t.Setenv(name, value)
	}
	var out, errb bytes.Buffer
	code := configcmd.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// configCases is the valid fixture used across the printing tests.
const configValidAll = `backend = "real"
dns = ["192.0.2.53"]
mem = 512
auth-token = "s3cr3t"
[log]
file = "/var/log/aiboxd.log"
`

// TestConfigCommandPrintsValuesInBothFlagPositions: a valid file prints its path
// and every parsed value, sorted, with the token redacted, on stdout; stderr is
// empty and the exit is 0. Both the "-config PATH" and "-config=PATH" spellings
// are accepted.
func TestConfigCommandPrintsValuesInBothFlagPositions(t *testing.T) {
	p := testhelp.ConfigFile(t, configValidAll)
	want := "config: " + p + "\n" +
		"auth-token: (redacted)\n" +
		"backend: \"real\"\n" +
		"dns: [\"192.0.2.53\"]\n" +
		"mem: 512\n" +
		"log.file: \"/var/log/aiboxd.log\"\n"

	for _, args := range [][]string{
		{"-config", p},
		{"-config=" + p},
	} {
		code, stdout, stderr := runConfigCmd(t, nil, args...)
		if code != options.ExitOK {
			t.Fatalf("%v exited %d, want 0; stdout=%q stderr=%q", args, code, stdout, stderr)
		}
		if stderr != "" {
			t.Errorf("%v wrote stderr on success: %q", args, stderr)
		}
		if stdout != want {
			t.Errorf("%v stdout:\n%q\nwant:\n%q", args, stdout, want)
		}
	}
}

// TestConfigCommandJSONFlagEitherSide: -json is the command's own flag and is
// accepted on either side of -config, yielding the same document.
func TestConfigCommandJSONFlagEitherSide(t *testing.T) {
	p := testhelp.ConfigFile(t, configValidAll)
	codeA, outA, errA := runConfigCmd(t, nil, "-json", "-config", p)
	codeB, outB, errB := runConfigCmd(t, nil, "-config", p, "-json")
	if codeA != options.ExitOK || codeB != options.ExitOK {
		t.Fatalf("exit codes %d/%d, want 0/0; stderr=%q/%q", codeA, codeB, errA, errB)
	}
	if errA != "" || errB != "" {
		t.Errorf("stderr on success: %q / %q", errA, errB)
	}
	if outA != outB {
		t.Errorf("-json on either side differs:\n%q\n%q", outA, outB)
	}
}

// TestConfigCommandRedactsAuthTokenHuman: the token is ALWAYS "(redacted)" in the
// human report, and its value never reaches stdout.
func TestConfigCommandRedactsAuthTokenHuman(t *testing.T) {
	p := testhelp.ConfigFile(t, configValidAll)
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p)
	if code != options.ExitOK {
		t.Fatalf("exit %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "auth-token: (redacted)\n") {
		t.Errorf("the token is not redacted: %q", stdout)
	}
	if strings.Contains(stdout, "s3cr3t") {
		t.Errorf("the token value reached stdout: %q", stdout)
	}
}

// TestConfigCommandJSONShape: -json carries config, typed values and log.file, and
// the token is redacted there too.
func TestConfigCommandJSONShape(t *testing.T) {
	p := testhelp.ConfigFile(t, configValidAll)
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p, "-json")
	if code != options.ExitOK {
		t.Fatalf("exit %d, want 0; stderr=%q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr on success: %q", stderr)
	}
	if strings.Contains(stdout, "s3cr3t") {
		t.Errorf("the token value reached stdout: %q", stdout)
	}

	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON (%v):\n%s", err, stdout)
	}
	if got["config"] != p {
		t.Errorf("config = %v, want %q", got["config"], p)
	}
	values, ok := got["values"].(map[string]any)
	if !ok {
		t.Fatalf("values is not an object: %v", got["values"])
	}
	if values["auth-token"] != "(redacted)" {
		t.Errorf("auth-token = %v, want (redacted)", values["auth-token"])
	}
	if values["backend"] != "real" {
		t.Errorf("backend = %v, want \"real\"", values["backend"])
	}
	if mem, ok := values["mem"].(float64); !ok || mem != 512 {
		t.Errorf("mem = %v (%T), want 512", values["mem"], values["mem"])
	}
	dns, ok := values["dns"].([]any)
	if !ok || len(dns) != 1 || dns[0] != "192.0.2.53" {
		t.Errorf("dns = %v, want [\"192.0.2.53\"]", values["dns"])
	}
	log, ok := got["log"].(map[string]any)
	if !ok {
		t.Fatalf("log is not an object: %v", got["log"])
	}
	if log["file"] != "/var/log/aiboxd.log" {
		t.Errorf("log.file = %v, want /var/log/aiboxd.log", log["file"])
	}
}

// TestConfigCommandJSONOmitsLog: with no [log] table the JSON has no log key, and
// the human report has no log line.
func TestConfigCommandJSONOmitsLog(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\n")

	code, stdout, _ := runConfigCmd(t, nil, "-config", p)
	if code != options.ExitOK {
		t.Fatalf("human exit %d, want 0", code)
	}
	if strings.Contains(stdout, "log") {
		t.Errorf("human report carries a log line with no [log] table: %q", stdout)
	}

	code, stdout, _ = runConfigCmd(t, nil, "-config", p, "-json")
	if code != options.ExitOK {
		t.Fatalf("json exit %d, want 0", code)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if _, ok := got["log"]; ok {
		t.Errorf("log key present with no [log] table: %v", got["log"])
	}
}

// TestConfigCommandLogEmptyTable: a [log] table with no keys is "log: {}" in the
// human report and "{}" in JSON, not omitted.
func TestConfigCommandLogEmptyTable(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\n[log]\n")

	code, stdout, _ := runConfigCmd(t, nil, "-config", p)
	if code != options.ExitOK {
		t.Fatalf("human exit %d, want 0", code)
	}
	if !strings.Contains(stdout, "log: {}\n") {
		t.Errorf("empty [log] is not rendered as log: {}: %q", stdout)
	}

	code, stdout, _ = runConfigCmd(t, nil, "-config", p, "-json")
	if code != options.ExitOK {
		t.Fatalf("json exit %d, want 0", code)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if _, ok := got["log"]; !ok {
		t.Errorf("log key missing for an empty [log] table: %v", got)
	}
}

// TestConfigCommandMissingFile: an absent file is an operational failure (exit 1),
// stdout stays empty, and the message names the file exactly once.
func TestConfigCommandMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "absent.toml")
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p)
	if code != options.ExitFail {
		t.Fatalf("exit %d, want 1; stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on failure: %q", stdout)
	}
	if !strings.Contains(stderr, p) {
		t.Errorf("the refusal does not name the missing file %q: %q", p, stderr)
	}
	// The flag name -config is not part of a path: a message that named it in the
	// path slot read as `open -config /x: open /x: ...`, a malformed open with the
	// path twice.
	if strings.Contains(stderr, "-config") {
		t.Errorf("the refusal repeats the flag name: %q", stderr)
	}
	// And the path appears once: the wrapped os.Open error already carries it.
	if got := strings.Count(stderr, p); got != 1 {
		t.Errorf("the refusal names the path %d times, want once: %q", got, stderr)
	}
}

// TestConfigCommandEmptyFile: an empty file is refused, not treated as defaults.
func TestConfigCommandEmptyFile(t *testing.T) {
	code, stdout, stderr := runConfigCmd(t, nil, "-config", testhelp.ConfigFile(t, ""))
	if code != options.ExitFail {
		t.Fatalf("exit %d, want 1; stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on failure: %q", stdout)
	}
	if !strings.Contains(stderr, "empty") {
		t.Errorf("the refusal does not say the file is empty: %q", stderr)
	}
}

// TestConfigCommandInvalidFiles: every strictness rule exits 1 with empty stdout,
// and the message names the config path and the offending key.
func TestConfigCommandInvalidFiles(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		want string
	}{
		{"malformed", "backend = \"fake\n", ""},
		{"unknown-key", "backend = \"fake\"\nbogus = 1\n", "bogus"},
		{"wrong-type", "mem = \"lots\"\n", "mem"},
		{"bad-backend", "backend = \"nope\"\n", "backend"},
		{"relative-log", "backend = \"fake\"\n[log]\nfile = \"rel.log\"\n", "log"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := testhelp.ConfigFile(t, tc.cfg)
			code, stdout, stderr := runConfigCmd(t, nil, "-config", p)
			if code != options.ExitFail {
				t.Fatalf("exit %d, want 1; stderr=%q", code, stderr)
			}
			if stdout != "" {
				t.Errorf("stdout must be empty on failure: %q", stdout)
			}
			if !strings.HasPrefix(stderr, "FAILED: ") {
				t.Errorf("failure is not in the FAILED: shape: %q", stderr)
			}
			if !strings.Contains(stderr, p) {
				t.Errorf("the failure does not name the config path %q: %q", p, stderr)
			}
			if tc.want != "" && !strings.Contains(stderr, tc.want) {
				t.Errorf("the failure does not name %q: %q", tc.want, stderr)
			}
		})
	}
}

// TestConfigCommandAbsentConfigIsUsage: with no -config the command exits 2 and
// names the flag, even when AIBOXD_CONFIG is set — the variable is never consulted.
func TestConfigCommandAbsentConfigIsUsage(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\n")
	code, stdout, stderr := runConfigCmd(t, map[string]string{options.ConfigEnvName(): p})
	if code != options.ExitUsage {
		t.Fatalf("exit %d, want 2; stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on usage error: %q", stdout)
	}
	if !strings.Contains(stderr, "-"+options.ConfigFlagName()) {
		t.Errorf("the refusal does not name -%s: %q", options.ConfigFlagName(), stderr)
	}
}

// TestConfigCommandRejectsRunFlags: the run flags are not this command's, so
// -backend is a usage error (exit 2), not a setting.
func TestConfigCommandRejectsRunFlags(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\n")
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p, "-backend=fake")
	if code != options.ExitUsage {
		t.Fatalf("exit %d, want 2; stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on usage error: %q", stdout)
	}
	if !strings.Contains(stderr, "backend") {
		t.Errorf("the refusal does not name the rejected flag: %q", stderr)
	}
}

// TestConfigCommandRejectsStrayArgument: a positional after the flags is a usage
// error (exit 2).
func TestConfigCommandRejectsStrayArgument(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\n")
	code, stdout, _ := runConfigCmd(t, nil, "-config", p, "extra")
	if code != options.ExitUsage {
		t.Fatalf("exit %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on usage error: %q", stdout)
	}
}

// TestConfigCommandIgnoresEnvironment: AIBOXD_DNS cannot change what the file says
// (valid or invalid), and AIBOXD_CONFIG is irrelevant when -config is given.
func TestConfigCommandIgnoresEnvironment(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\ndns = [\"192.0.2.53\"]\n")

	base, baseOut, _ := runConfigCmd(t, nil, "-config", p)

	for _, dns := range []string{"203.0.113.9", "not-an-ip"} {
		code, stdout, stderr := runConfigCmd(t, map[string]string{
			options.DNSEnvName():    dns,
			options.ConfigEnvName(): filepath.Join(t.TempDir(), "other.toml"),
		}, "-config", p)
		if code != options.ExitOK {
			t.Fatalf("AIBOXD_DNS=%q changed the exit to %d; stderr=%q", dns, code, stderr)
		}
		if stdout != baseOut {
			t.Errorf("AIBOXD_DNS=%q changed the report:\n%q\n%q", dns, stdout, baseOut)
		}
	}
	if base != options.ExitOK {
		t.Fatalf("baseline exit %d", base)
	}
}

// TestConfigCommandHelp: the page names the command and documents -config, -json,
// EXIT STATUS and the examples; asking for it exits 0.
func TestConfigCommandHelp(t *testing.T) {
	page := configcmd.Usage()
	for _, want := range []string{
		"aiboxd config -",
		"-config",
		"-json",
		"EXIT STATUS",
		"EXAMPLES",
		"aiboxd -config /etc/aiboxd/config.toml config",
		"aiboxd config -config /etc/aiboxd/config.toml -json",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the help page does not contain %q:\n%s", want, page)
		}
	}

	code, stdout, stderr := runConfigCmd(t, nil, "-h")
	if code != options.ExitOK {
		t.Fatalf("config -h exited %d, want 0; stderr=%q", code, stderr)
	}
	if stderr != "" {
		t.Errorf("config -h wrote stderr: %q", stderr)
	}
	if !strings.Contains(stdout, "aiboxd config -") {
		t.Errorf("config -h did not print the page: %q", stdout)
	}
}

// TestConfigResolveConfigFile exercises the resolver directly: it returns the
// options.Options, the root's values and the parsed doc, with the [log] file recorded.
func TestConfigResolveConfigFile(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"real\"\n[log]\nfile = \"/var/log/aiboxd.log\"\n")
	opts, root, doc, err := options.ResolveConfigFile(p)
	if err != nil {
		t.Fatalf("options.ResolveConfigFile: %v", err)
	}
	if doc == nil {
		t.Fatal("options.ResolveConfigFile returned a nil doc")
	}
	if opts.Backend() != options.BackendReal {
		t.Errorf("backend = %q, want %q", opts.Backend(), options.BackendReal)
	}
	if root.ConfigPath() != p {
		t.Errorf("root.ConfigPath() = %q, want %q", root.ConfigPath(), p)
	}
	if root.LogFile() != "/var/log/aiboxd.log" {
		t.Errorf("root.LogFile() = %q, want /var/log/aiboxd.log", root.LogFile())
	}
}

// TestConfigCommandNeverEchoesAuthToken: a file holding the token plus any defect
// never echoes the value back through the config command, in either a config
// parse error or a policy error. (TestAuthTokenNeverAppearsInAnError already
// covers the ResolveConfig path; this one covers configcmd.Run's.)
func TestConfigCommandNeverEchoesAuthToken(t *testing.T) {
	const secret = "super-secret-token"
	for _, cfg := range []string{
		"auth-token = \"" + secret + "\"\nbogus-key = 1\n",      // unknown key
		"auth-token = \"" + secret + "\"\nmem = \"lots\"\n",     // wrong type
		"auth-token = \"" + secret + "\"\nbackend = \"nope\"\n", // invalid policy
	} {
		code, stdout, stderr := runConfigCmd(t, nil, "-config", testhelp.ConfigFile(t, cfg))
		if code != options.ExitFail {
			t.Fatalf("exit %d, want 1; stderr=%q", code, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout must be empty on failure: %q", stdout)
		}
		if strings.Contains(stderr, secret) {
			t.Errorf("the token value reached the error: %q", stderr)
		}
	}
}

// TestConfigIsDispatchedByName is the DISPATCH-LEVEL half of `config`: the tests
// above call configcmd.Run directly and pass whether or not the table knows the
// name. Through the root dispatcher, `aiboxd config ...` must reach configcmd.Run,
// in BOTH -config positions, and a bare `config -h` must exit 0 on the command's page.
//
// MUTATION: drop `config` from the dispatch table → red on "no such command".
// Route it to a verb that does not split the root flags → red on the
// root-position spelling, because -config would then be its unknown flag.
func TestConfigIsDispatchedByName(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"real\"\n")
	want := "config: " + p + "\nbackend: \"real\"\n"

	for _, args := range [][]string{
		{"-config", p, "config"},
		{"config", "-config", p},
	} {
		// The root's own splitter moves a preceding -config into the root's argv;
		// this package must not import the root, so the same exported helper
		// reproduces it and both spellings reach configcmd.Run as one argv.
		root, rest := options.SplitRootConfig(args)
		code, stdout, stderr := runConfig(t, append(root, rest[1:]...)...)
		if code != options.ExitOK {
			t.Fatalf("%v exited %d, want 0 (stderr %q)", args, code, stderr)
		}
		if stdout != want {
			t.Errorf("%v stdout = %q, want %q", args, stdout, want)
		}
	}

	code, stdout, stderr := runConfig(t, "config", "-h")
	if code != options.ExitOK {
		t.Fatalf("aiboxd config -h exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != configcmd.Usage() {
		t.Errorf("aiboxd config -h did not print the command's page:\n%q", stdout)
	}

	// No -config and no AIBOXD_CONFIG fallback: usage, and nothing parsed.
	code, stdout, stderr = runConfig(t, "config")
	if code != options.ExitUsage {
		t.Fatalf("aiboxd config with no -config exited %d, want %d (usage): %q",
			code, options.ExitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "-config") {
		t.Errorf("the refusal does not name -config: %q", stderr)
	}
}

// runConfig runs `aiboxd config <args...>` in-process and returns its exit code
// and streams. The verb is reached through its own entry point because this
// package must not import the root dispatcher. args is the argv AFTER the
// command name: pass "-config", p, "keys" — not "config", "-config", p, "keys".
func runConfig(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb strings.Builder
	code = configcmd.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// This second half pins the ROUTER: `aiboxd config` is one command with two
// faces. A first argument of set|get|unset|keys is a verb and is dispatched to
// configwrite; anything else falls through to the validator, whose behavior is
// byte-for-byte what it was before the verbs existed.

// TestConfigBareCallIsUnchanged pins the tap root of the router: BARE
// `aiboxd config` with a -config path still prints the validator's report,
// stdout only, exit 0 — the verb table is not consulted and does not shadow it.
//
// MUTATION: make the router treat the first argument as a verb position and
// `config -config <path>` becomes "needs a verb" → red.
func TestConfigBareCallIsUnchanged(t *testing.T) {
	p := testhelp.ConfigFile(t, configValidAll)
	want := "config: " + p + "\n" +
		"auth-token: (redacted)\n" +
		"backend: \"real\"\n" +
		"dns: [\"192.0.2.53\"]\n" +
		"mem: 512\n" +
		"log.file: \"/var/log/aiboxd.log\"\n"

	for _, args := range [][]string{
		{"-config", p},
		{"-config=" + p},
		{"-json=false", "-config", p},
	} {
		code, stdout, stderr := runConfig(t, args...)
		if code != options.ExitOK {
			t.Fatalf("%v exited %d, want 0; stdout=%q stderr=%q", args, code, stdout, stderr)
		}
		if stderr != "" {
			t.Errorf("%v wrote stderr on success: %q", args, stderr)
		}
		if stdout != want {
			t.Errorf("%v stdout:\n%q\nwant:\n%q", args, stdout, want)
		}
	}
}

// TestConfigBareCallStillRequiresAPath: the router must not invent a default
// path, not even for a verb-shaped argv. With no -config the validator's own
// usage refusal is unchanged: exit 2, stdout empty, and -config named.
func TestConfigBareCallStillRequiresAPath(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"-json"},
	} {
		code, stdout, stderr := runConfig(t, args...)
		if code != options.ExitUsage {
			t.Errorf("%v exited %d, want %d; stderr=%q", args, code, options.ExitUsage, stderr)
		}
		if stdout != "" {
			t.Errorf("%v printed %q on stdout on a usage error", args, stdout)
		}
		if !strings.Contains(stderr, "-config") {
			t.Errorf("%v refusal does not name -config: %q", args, stderr)
		}
	}
}

// TestConfigSetGetUnsetKeysAreReachable: each verb is dispatched from under
// `config` and the file is edited. The key under test is http, a restart-only
// key, so no systemctl seam is needed.
func TestConfigSetGetUnsetKeysAreReachable(t *testing.T) {
	p := testhelp.ConfigFile(t, "backend = \"fake\"\nhttp = \"127.0.0.1:8081\"\n")

	code, stdout, stderr := runConfig(t, "-config", p, "keys")
	if code != options.ExitOK {
		t.Fatalf("config keys exited %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "http") {
		t.Errorf("config keys output %q does not list http", stdout)
	}

	code, stdout, stderr = runConfig(t, "-config", p, "set", "http", "127.0.0.1:9090")
	if code != options.ExitOK {
		t.Fatalf("config set exited %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "restart required") {
		t.Errorf("config set stdout = %q, want the class line", stdout)
	}

	code, stdout, stderr = runConfig(t, "-config", p, "get", "http")
	if code != options.ExitOK {
		t.Fatalf("config get exited %d, want 0; stderr=%q", code, stderr)
	}
	if stdout != "127.0.0.1:9090\n" {
		t.Errorf("config get stdout = %q, want the new value", stdout)
	}

	code, stdout, stderr = runConfig(t, "-config", p, "unset", "http")
	if code != options.ExitOK {
		t.Fatalf("config unset exited %d, want 0; stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "http unset") {
		t.Errorf("config unset stdout = %q", stdout)
	}

	// The root -config works on the far side of the verb too.
	code, _, stderr = runConfig(t, "keys", "-config", p)
	if code != options.ExitOK {
		t.Errorf("config keys -config exited %d, want 0; stderr=%q", code, stderr)
	}
}

// TestConfigNewVerbsUseTheValidator: the verbs keep configwrite's rules — the
// file is never created — and a value the validator rejects changes nothing.
func TestConfigNewVerbsUseTheValidator(t *testing.T) {
	absent := filepath.Join(t.TempDir(), "absent.toml")
	code, stdout, stderr := runConfig(t, "-config", absent, "set", "http", "127.0.0.1:9090")
	if code != options.ExitFail {
		t.Fatalf("set on a missing file exited %d, want 1; stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on failure: %q", stdout)
	}
	if !strings.Contains(stderr, "does not exist") {
		t.Errorf("stderr = %q, want an explicit missing-file refusal", stderr)
	}
	if _, err := os.Stat(absent); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file was created; stat err = %v", err)
	}

	p := testhelp.ConfigFile(t, "backend = \"fake\"\nmax-sandboxes = 4\n")
	before := configBody(t, p)
	if code, _, _ := runConfig(t, "-config", p, "set", "max-sandboxes", "lots"); code == options.ExitOK {
		t.Errorf("set to an invalid value exited 0, want a refusal")
	}
	if got := configBody(t, p); got != before {
		t.Errorf("the file changed after a refused value: %q", got)
	}
}

// TestConfigHelpListsTheFourVerbs: `aiboxd config -h` is ONE page carrying both
// faces — the validator's usage and the four verbs — so an operator who types
// `-h` sees everything the command can do.
//
// MUTATION: print only the validator page → red on the missing verbs.
func TestConfigHelpListsTheFourVerbs(t *testing.T) {
	page := configcmd.Usage()
	for _, want := range []string{
		"aiboxd config",
		"-config",
		"-json",
		"VERBS",
		"set ",
		"get ",
		"unset ",
		"keys",
		"RELOAD",
		"EXIT STATUS",
		"EXAMPLES",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("`config -h` does not contain %q:\n%s", want, page)
		}
	}

	code, stdout, stderr := runConfig(t, "-h")
	if code != options.ExitOK {
		t.Fatalf("config -h exited %d, want 0; stderr=%q", code, stderr)
	}
	if stdout != page {
		t.Errorf("config -h did not print the page:\n%q", stdout)
	}
}

// TestConfigVerbHelpHasItsOwnPage: `aiboxd config set -h` documents set alone:
// it names `config set` and carries set's own flags (-reload), which get does
// not have, so a verb page is not the group page wearing a verb name.
func TestConfigVerbHelpHasItsOwnPage(t *testing.T) {
	for _, verb := range []string{"set", "get", "unset", "keys"} {
		code, stdout, stderr := runConfig(t, verb, "-h")
		if code != options.ExitOK {
			t.Errorf("config %s -h exited %d, want 0; stderr=%q", verb, code, stderr)
			continue
		}
		if !strings.Contains(stdout, "config "+verb) {
			t.Errorf("config %s -h does not name the verb:\n%s", verb, stdout)
		}
		if stdout == configcmd.Usage() {
			t.Errorf("config %s -h printed the group page, not the verb's", verb)
		}
	}
	_, stdout, _ := runConfig(t, "set", "-h")
	if !strings.Contains(stdout, "-reload") {
		t.Errorf("config set -h does not document -reload:\n%s", stdout)
	}
	_, stdout, _ = runConfig(t, "get", "-h")
	if strings.Contains(stdout, "-reload") {
		t.Errorf("config get -h documents -reload, which get does not accept:\n%s", stdout)
	}
}

// configBody reads the config file's bytes, failing the test on a read error.
func configBody(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
