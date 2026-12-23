package tests

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"aiboxd/internal/tools/devgate/gates"
	"aiboxd/internal/tools/devgate/gates/proc"
)

// This file is the startup half of the bearer-token gate: -auth-token, its
// AIBOXD_AUTH_TOKEN fallback, and the refusal to start when neither supplies
// one.
//
// The ordering matters as much as the rule. A daemon that started its listener
// and THEN discovered it had no token would be reachable for as long as the
// check took, so serveHTTP validates before it binds.

// resolveAuthTokenForTest resolves -auth-token the way the daemon does, from argv
// and the environment.
//
// Parsing is load-bearing for the same reason resolveGIDPolicyWithArgs parses:
// the precedence is "flag when SET, else the environment", and "set" is the
// registered flag's own state — never a comparison against the default. It goes
// through options.ResolveConfig, so the chain a test measures is the chain the binary
// runs.
func resolveAuthTokenForTest(t *testing.T, env string, args ...string) (string, error) {
	t.Helper()
	o, _, err := options.ResolveConfig(nil, args, testhelp.EnvLookup(map[string]string{options.AuthTokenEnvName(): env}))
	if err != nil {
		return "", err
	}
	return o.ResolveAuthToken()
}

// parseOptions is options.ResolveConfig with no root argv: the options.Options a bare `aiboxd
// run <args>` would hold, for a test that measures a single value.
func parseOptions(t *testing.T, args ...string) (*options.Options, error) {
	t.Helper()
	o, _, err := options.ResolveConfig(nil, args, testhelp.EnvLookup(nil))
	return o, err
}

// --- the refusal ------------------------------------------------------------

// TestDaemonRefusesToStartWithoutAnAuthToken is the operator's decision, as a
// test: no flag, no environment variable, no daemon.
//
// MUTATION it exists to catch: falling back to serving without auth. A daemon
// that "helpfully" started unauthenticated when the token was missing would
// make every other test in this change pass and the deployment open, which is
// exactly what a required credential exists to prevent.
//
// The error must NAME the flag, in the same style as RequireAsset
// (options/assets/assets.go:18-32): fail closed, name what is missing.
func TestDaemonRefusesToStartWithoutAnAuthToken(t *testing.T) {
	_, err := resolveAuthTokenForTest(t, "")
	if err == nil {
		t.Fatal("no -auth-token and no " + options.AuthTokenEnvName() + ": startup was allowed. A daemon " +
			"that authenticates nothing must refuse to run, not serve the API to every " +
			"local process")
	}
	for _, want := range []string{"-auth-token", options.AuthTokenEnvName()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the startup error %q does not mention %s; the operator's whole "+
				"diagnosis is knowing what to set", err, want)
		}
	}

	// Empty is unset: -auth-token="" must not be read as "the operator chose
	// the empty token", which would compare equal to an empty Bearer value.
	if _, err := resolveAuthTokenForTest(t, "", "-auth-token="); err == nil {
		t.Fatal("-auth-token= (empty) was accepted; an empty token is no token")
	}
	// So is a whitespace-only value, which is what a mis-quoted shell variable
	// produces.
	if _, err := resolveAuthTokenForTest(t, "", "-auth-token=   "); err == nil {
		t.Fatal("-auth-token='   ' (whitespace) was accepted; that is not a credential")
	}
}

// TestEnvSuppliesTheTokenWhenTheFlagIsAbsent: the environment is the deployment
// path (a unit file, a container env), and it must work with no flag at all.
func TestEnvSuppliesTheTokenWhenTheFlagIsAbsent(t *testing.T) {
	const fromEnv = "token-from-the-environment"
	got, err := resolveAuthTokenForTest(t, fromEnv)
	if err != nil {
		t.Fatalf("resolveAuthToken with only %s set: %v", options.AuthTokenEnvName(), err)
	}
	if got != fromEnv {
		t.Fatalf("token = %q, want %q", got, fromEnv)
	}
}

// TestFlagWinsOverEnv: both set, the flag is used. This is the precedence the
// operator stated, and the reverse would make `aiboxd -auth-token=X` silently
// serve with whatever the environment said.
func TestFlagWinsOverEnv(t *testing.T) {
	const (
		fromEnv  = "token-from-the-environment"
		fromFlag = "token-from-the-flag"
	)
	got, err := resolveAuthTokenForTest(t, fromEnv, "-auth-token="+fromFlag)
	if err != nil {
		t.Fatalf("resolveAuthToken: %v", err)
	}
	if got != fromFlag {
		t.Fatalf("token = %q, want the flag's %q; the environment must not override an "+
			"explicit flag", got, fromFlag)
	}
}

// TestAuthTokenIsNotRequiredWhenNoAPIIsServed: -http empty runs the CLI demo,
// which opens no socket and therefore has nothing to authenticate. Requiring a
// token there would break the bare `aiboxd` invocation for no security gain
// and would lie about what the flag protects.
func TestAuthTokenIsNotRequiredWhenNoAPIIsServed(t *testing.T) {
	o, err := parseOptions(t)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := o.ResolveAuthTokenOnlyForAPI(false); err != nil {
		t.Fatalf("a process that serves no HTTP API was made to supply a token: %v", err)
	}
	// And it IS required when the API is served, from the same entry point.
	if err := o.ResolveAuthTokenOnlyForAPI(true); err == nil {
		t.Fatal("the API is served and no token was supplied, yet startup was allowed")
	}
}

// --- nothing logs or echoes the token ---------------------------------------

// TestAuthDoesNotLogTheToken: the token must appear in no startup line and no
// error message. The summary is the only startup line that mentions
// configuration, so it is checked by VALUE with a token present.
func TestAuthDoesNotLogTheToken(t *testing.T) {
	const secret = "s3cr3t-token-value-that-must-not-be-printed"
	path := filepath.Join(t.TempDir(), "token")
	o, err := parseOptions(t, "-auth-token="+secret, "-backend=real", "-token-file="+path)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The summary now reports where the daemon's credential came FROM, so the
	// token has to be options.ResolveConfig first — and the options.ResolveConfig value must not reach the
	// line either.
	token, src, terr := o.ResolveStartupToken()
	if terr != nil {
		t.Fatalf("resolveStartupToken: %v", terr)
	}
	if token != secret {
		t.Fatalf("resolveAuthToken = %q, want the supplied %q", token, secret)
	}
	if got := o.Summarize(o.NewVMIDs(), []string{"203.0.113.9"}, o.AuthSummary(token, src)); strings.Contains(got, secret) {
		t.Fatalf("the startup summary contains the token: %q", got)
	}
	// The summary must still say auth is ON, or an operator cannot tell from
	// the log that the daemon is protected.
	if got := o.Summarize(o.NewVMIDs(), []string{"203.0.113.9"}, o.AuthSummary(token, src)); !strings.Contains(got, options.AuthEnabledSummary) {
		t.Errorf("the startup summary %q does not say auth is enabled (%q)", got, options.AuthEnabledSummary)
	}
	if strings.Contains(options.AuthEnabledSummary, secret) {
		t.Fatalf("options.AuthEnabledSummary is the secret: %q", options.AuthEnabledSummary)
	}
	// And the summary line's own text: the auth field is where a "helpful" edit
	// would put the value.
	if line := o.AuthSummary(token, src); strings.Contains(line, secret) {
		t.Fatalf("the auth summary line contains the token: %q", line)
	}

	// And the refusal errors must not echo a supplied value: a bad flag is the
	// one place the raw string could leak.
	_, rerr := resolveAuthTokenForTest(t, "", "-auth-token= \t"+secret+" ")
	if rerr != nil && strings.Contains(rerr.Error(), secret) {
		t.Fatalf("the startup error echoes the token: %v", rerr)
	}
}

// TestTheFlagHelpDoesNotSuggestAnInsecureDefault pins that the help text does
// not present an empty or example token as the default, which would invite a
// copy-paste deployment with a known value.
//
// Requiredness and the fail-closed rule left the OPTIONS line when it was cut to
// a phrase: the marker is the renderer's "(required)", and the refusal is stated
// in `run -h`'s REAL BACKEND options.Section. Both are asserted on the RENDERED page, so
// the rule is still checked where an operator reads it.
func TestTheFlagHelpDoesNotSuggestAnInsecureDefault(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	f := fs.Lookup(options.AuthTokenFlagName())
	if f == nil {
		t.Fatal("no -auth-token flag registered")
	}
	if f.DefValue != "" {
		t.Errorf("-auth-token has a non-empty default %q; a default token is a published "+
			"credential", f.DefValue)
	}

	// The OPTIONS line is a phrase; it still names the environment fallback, or
	// an operator with no way to pass argv never learns it exists.
	if !strings.Contains(f.Usage, options.AuthTokenEnvName()) {
		t.Errorf("-auth-token help does not mention %s: %q", options.AuthTokenEnvName(), f.Usage)
	}

	// The marker: -auth-token is required and the page says so.
	rows := testhelp.OptionRowsByFlag(t, testhelp.RootHelp(t))
	row, ok := rows[options.AuthTokenFlagName()]
	if !ok {
		t.Fatalf("-%s is not documented on the root page", options.AuthTokenFlagName())
	}
	if !strings.Contains(row.Desc, "(required)") {
		t.Errorf("-%s is required but its OPTIONS entry does not say so: %q",
			options.AuthTokenFlagName(), row.Desc)
	}

	// The rule itself: `run -h` states that the daemon refuses to start rather
	// than serve an unauthenticated socket.
	runHelp := options.RunUsage()
	prose := strings.ToLower(testhelp.SectionBody(t, runHelp, "REAL BACKEND"))
	if !strings.Contains(prose, "refuse") {
		t.Errorf("run -h's REAL BACKEND options.Section does not state the fail-closed rule; the "+
			"marker alone does not tell an operator what happens:\n%s", prose)
	}
}

// --- the server is given the token ------------------------------------------

// --- the gate's own wiring --------------------------------------------------

// TestConformanceRunnerPassesTheTokenToBothSides is the end-to-end wiring check
// that no unit of the harness makes on its own: `aiboxd dev conformance` starts
// the daemon and runs live.mjs against it, and the daemon needs a token. The run
// must hand one to EACH side — the daemon in its environment, the driver in its
// — or the readiness probe times out (daemon side missing) and the driver is
// Unauthorized end to end (driver side missing).
//
// This used to read the `make conformance` recipe as text. The target is retired
// in favour of the Go runner, so the assertion follows the runner. It asserts on
// what the processes are actually SPAWNED with, through proc.SetCommand, rather
// than on a constant: a constant could be right while the wiring dropped it.
func TestConformanceRunnerPassesTheTokenToBothSides(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"aiboxd", "conformance"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "conformance", "one.test.mjs"), []byte("// test\n"), 0o644); err != nil {
		t.Fatalf("write test file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "conformance", "live.mjs"), []byte("// driver\n"), 0o644); err != nil {
		t.Fatalf("write driver: %v", err)
	}

	var (
		daemonCmd    *exec.Cmd
		daemonArgs   []string
		driverCmd    *exec.Cmd
		driverNative bool
	)
	// The daemon "process" is a sleeper, which stays alive and is killed by the
	// harness's cleanup; the recorder still sees the argv and environment the
	// harness built before it hands the command over. The readiness poll is
	// answered by a real loopback listener on a kernel-assigned port, so the test
	// never depends on timing or sleeps.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(ln)
	defer srv.Close()
	defer gates.SetFreePort(func() (int, error) { return port, nil })()

	defer proc.SetCommand(func(name string, args ...string) *exec.Cmd {
		if filepath.Base(name) == "node" && len(args) == 1 && args[0] == "--version" {
			return exec.Command("/bin/sh", "-c", "echo v26.5.0")
		}
		if filepath.Base(name) == "aiboxd" {
			daemonArgs = args
			// The returned command IS the one the harness mutates: it appends
			// AIBOXD_AUTH_TOKEN to cmd.Env after this callback returns, so the
			// assertion below reads daemonCmd.Env and sees what was really spawned.
			daemonCmd = exec.Command("/bin/sh", "-c", "exec sleep 30")
			return daemonCmd
		}
		if len(args) > 0 && strings.HasSuffix(args[len(args)-1], "live.mjs") {
			driverNative = true
			driverCmd = exec.Command("/bin/sh", "-c", "exit 0")
			return driverCmd
		}
		return exec.Command("/bin/sh", "-c", "exit 0")
	})()

	var stdout, stderr bytes.Buffer
	if code := gates.Conformance(gates.ConformanceOptions{
		Go: "go", Node: "node", Npm: "npm", Ldflags: "-X x=y",
		Root: root, DirAiboxd: "aiboxd", DirConformance: "conformance",
	}, &stdout, &stderr); code != 0 {
		t.Fatalf("Conformance() = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}

	want := "AIBOXD_AUTH_TOKEN=" + gates.ConformanceToken
	if daemonCmd == nil {
		t.Fatal("the harness never spawned the daemon; the token assertions would pass vacuously")
	}
	if !hasEnv(daemonCmd.Env, want) {
		t.Errorf("the daemon is not started with %s; it refuses to start without a token, so the "+
			"rendezvous never becomes ready", want)
	}
	if !driverNative {
		t.Fatal("the harness never spawned live.mjs; the driver step is the half this test exists for")
	}
	if !hasEnv(driverCmd.Env, want) {
		t.Errorf("the driver is not run with %s; it reads the token from the environment, so it "+
			"would be Unauthorized end to end", want)
	}
	// The token reaches the daemon through its config file, not its argv: it is
	// a credential, and argv is world-readable in /proc.
	for _, a := range daemonArgs {
		if strings.Contains(a, gates.ConformanceToken) {
			t.Errorf("the token is on the daemon's argv (%q); it belongs in the environment", a)
		}
	}
}

// hasEnv reports whether entries holds exactly entry.
func hasEnv(entries []string, entry string) bool {
	for _, e := range entries {
		if e == entry {
			return true
		}
	}
	return false
}

// TestLiveDriverSendsTheTokenThroughTheSDK: live.mjs's assertions are not
// changed, so the token has to reach the wire through the SDK's own `token`
// option. A hand-rolled Authorization header would bypass the client the gate
// exists to exercise.
func TestLiveDriverSendsTheTokenThroughTheSDK(t *testing.T) {
	b, err := os.ReadFile("../../../../../../../conformance/live.mjs")
	if err != nil {
		t.Fatalf("read live.mjs: %v", err)
	}
	src := string(b)
	if !strings.Contains(src, "token,") && !strings.Contains(src, "token:") {
		t.Fatalf("live.mjs no longer passes a token through the SDK client options.Options; the daemon " +
			"401s every request")
	}
	if !strings.Contains(src, "AIBOXD_AUTH_TOKEN") {
		t.Fatalf("live.mjs does not read AIBOXD_AUTH_TOKEN, so it cannot send the credential " +
			"the Makefile gives the daemon")
	}
	if strings.Contains(src, "dummy-token-not-a-jwt") {
		t.Errorf("live.mjs still hardcodes the old dummy token; the daemon compares the " +
			"presented token to the configured one")
	}
	// The assertion set is not part of this change: the two behavioural claims
	// must still be there, and the pinned SDK must not have been swapped.
	for _, want := range []string{`"hello\\n"`, "exitCode === 7"} {
		if !strings.Contains(src, want) {
			t.Errorf("live.mjs lost the assertion %q; this change may only thread a token", want)
		}
	}
}
