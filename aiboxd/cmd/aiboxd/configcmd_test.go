package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// This file pins `aiboxd config`: validate a config file and print the values it
// PARSED, without applying the environment, the run flags, or any host read.
//
// Every test calls configCmd/configUsage DIRECTLY rather than through cliMain:
// the dispatch-table registration of `config` is a separate step, so these tests
// must not depend on it. The two -config positions that cliMain produces both
// reach configCmd as the same root argv, which splitRootConfig then consumes.

// runConfigCmd calls configCmd with the daemon's environment cleared, so a
// variable left in the runner's environment cannot decide the outcome of a test
// that is about the file alone.
func runConfigCmd(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	clearDaemonEnv(t)
	for name, value := range env {
		t.Setenv(name, value)
	}
	var out, errb bytes.Buffer
	code := configCmd(args, &out, &errb)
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
	p := configFile(t, configValidAll)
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
		if code != exitOK {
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
	p := configFile(t, configValidAll)
	codeA, outA, errA := runConfigCmd(t, nil, "-json", "-config", p)
	codeB, outB, errB := runConfigCmd(t, nil, "-config", p, "-json")
	if codeA != exitOK || codeB != exitOK {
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
	p := configFile(t, configValidAll)
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p)
	if code != exitOK {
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
	p := configFile(t, configValidAll)
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p, "-json")
	if code != exitOK {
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
	p := configFile(t, "backend = \"fake\"\n")

	code, stdout, _ := runConfigCmd(t, nil, "-config", p)
	if code != exitOK {
		t.Fatalf("human exit %d, want 0", code)
	}
	if strings.Contains(stdout, "log") {
		t.Errorf("human report carries a log line with no [log] table: %q", stdout)
	}

	code, stdout, _ = runConfigCmd(t, nil, "-config", p, "-json")
	if code != exitOK {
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
	p := configFile(t, "backend = \"fake\"\n[log]\n")

	code, stdout, _ := runConfigCmd(t, nil, "-config", p)
	if code != exitOK {
		t.Fatalf("human exit %d, want 0", code)
	}
	if !strings.Contains(stdout, "log: {}\n") {
		t.Errorf("empty [log] is not rendered as log: {}: %q", stdout)
	}

	code, stdout, _ = runConfigCmd(t, nil, "-config", p, "-json")
	if code != exitOK {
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
	if code != exitFail {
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
	code, stdout, stderr := runConfigCmd(t, nil, "-config", configFile(t, ""))
	if code != exitFail {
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
			p := configFile(t, tc.cfg)
			code, stdout, stderr := runConfigCmd(t, nil, "-config", p)
			if code != exitFail {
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
	p := configFile(t, "backend = \"fake\"\n")
	code, stdout, stderr := runConfigCmd(t, map[string]string{configEnv: p})
	if code != exitUsage {
		t.Fatalf("exit %d, want 2; stderr=%q", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on usage error: %q", stdout)
	}
	if !strings.Contains(stderr, "-"+configFlag) {
		t.Errorf("the refusal does not name -%s: %q", configFlag, stderr)
	}
}

// TestConfigCommandRejectsRunFlags: the run flags are not this command's, so
// -backend is a usage error (exit 2), not a setting.
func TestConfigCommandRejectsRunFlags(t *testing.T) {
	p := configFile(t, "backend = \"fake\"\n")
	code, stdout, stderr := runConfigCmd(t, nil, "-config", p, "-backend=fake")
	if code != exitUsage {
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
	p := configFile(t, "backend = \"fake\"\n")
	code, stdout, _ := runConfigCmd(t, nil, "-config", p, "extra")
	if code != exitUsage {
		t.Fatalf("exit %d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("stdout must be empty on usage error: %q", stdout)
	}
}

// TestConfigCommandIgnoresEnvironment: AIBOXD_DNS cannot change what the file says
// (valid or invalid), and AIBOXD_CONFIG is irrelevant when -config is given.
func TestConfigCommandIgnoresEnvironment(t *testing.T) {
	p := configFile(t, "backend = \"fake\"\ndns = [\"192.0.2.53\"]\n")

	base, baseOut, _ := runConfigCmd(t, nil, "-config", p)

	for _, dns := range []string{"203.0.113.9", "not-an-ip"} {
		code, stdout, stderr := runConfigCmd(t, map[string]string{
			dnsEnv:    dns,
			configEnv: filepath.Join(t.TempDir(), "other.toml"),
		}, "-config", p)
		if code != exitOK {
			t.Fatalf("AIBOXD_DNS=%q changed the exit to %d; stderr=%q", dns, code, stderr)
		}
		if stdout != baseOut {
			t.Errorf("AIBOXD_DNS=%q changed the report:\n%q\n%q", dns, stdout, baseOut)
		}
	}
	if base != exitOK {
		t.Fatalf("baseline exit %d", base)
	}
}

// TestConfigCommandHelp: the page names the command and documents -config, -json,
// EXIT STATUS and the examples; asking for it exits 0.
func TestConfigCommandHelp(t *testing.T) {
	page := configUsage()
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
	if code != exitOK {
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
// options, the root's values and the parsed doc, with the [log] file recorded.
func TestConfigResolveConfigFile(t *testing.T) {
	p := configFile(t, "backend = \"real\"\n[log]\nfile = \"/var/log/aiboxd.log\"\n")
	opts, root, doc, err := resolveConfigFile(p)
	if err != nil {
		t.Fatalf("resolveConfigFile: %v", err)
	}
	if doc == nil {
		t.Fatal("resolveConfigFile returned a nil doc")
	}
	if opts.backend != backendReal {
		t.Errorf("backend = %q, want %q", opts.backend, backendReal)
	}
	if root.configPath != p {
		t.Errorf("root.configPath = %q, want %q", root.configPath, p)
	}
	if root.logFile != "/var/log/aiboxd.log" {
		t.Errorf("root.logFile = %q, want /var/log/aiboxd.log", root.logFile)
	}
}

// TestConfigCommandNeverEchoesAuthToken: a file holding the token plus any defect
// never echoes the value back through the config command, in either a config
// parse error or a policy error. (TestAuthTokenNeverAppearsInAnError already
// covers the resolveConfig path; this one covers configCmd's.)
func TestConfigCommandNeverEchoesAuthToken(t *testing.T) {
	const secret = "super-secret-token"
	for _, cfg := range []string{
		"auth-token = \"" + secret + "\"\nbogus-key = 1\n",      // unknown key
		"auth-token = \"" + secret + "\"\nmem = \"lots\"\n",     // wrong type
		"auth-token = \"" + secret + "\"\nbackend = \"nope\"\n", // invalid policy
	} {
		code, stdout, stderr := runConfigCmd(t, nil, "-config", configFile(t, cfg))
		if code != exitFail {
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
// above call configCmd directly and pass whether or not the table knows the
// name. Through cliMain, `aiboxd config ...` must reach configCmd, in BOTH
// -config positions, and a bare `config -h` must exit 0 on the command's page.
//
// MUTATION: drop `config` from the dispatch table → red on "no such command".
// Route it to a verb that does not split the root flags → red on the
// root-position spelling, because -config would then be its unknown flag.
func TestConfigIsDispatchedByName(t *testing.T) {
	p := configFile(t, "backend = \"real\"\n")
	want := "config: " + p + "\nbackend: \"real\"\n"

	for _, args := range [][]string{
		{"-config", p, "config"},
		{"config", "-config", p},
	} {
		code, stdout, stderr := cli(t, nil, args...)
		if code != exitOK {
			t.Fatalf("%v exited %d, want 0 (stderr %q)", args, code, stderr)
		}
		if stdout != want {
			t.Errorf("%v stdout = %q, want %q", args, stdout, want)
		}
	}

	code, stdout, stderr := cli(t, nil, "config", "-h")
	if code != exitOK {
		t.Fatalf("aiboxd config -h exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != configUsage() {
		t.Errorf("aiboxd config -h did not print the command's page:\n%q", stdout)
	}

	// No -config and no AIBOXD_CONFIG fallback: usage, and nothing parsed.
	code, stdout, stderr = cli(t, nil, "config")
	if code != exitUsage {
		t.Fatalf("aiboxd config with no -config exited %d, want %d (usage): %q",
			code, exitUsage, stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error printed %q on stdout", stdout)
	}
	if !strings.Contains(stderr, "-config") {
		t.Errorf("the refusal does not name -config: %q", stderr)
	}
}
