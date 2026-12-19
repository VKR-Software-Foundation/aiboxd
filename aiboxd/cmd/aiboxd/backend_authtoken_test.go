package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/httpapi"
	"aiboxd/internal/app"
	"aiboxd/internal/domain"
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
// through resolveConfig, so the chain a test measures is the chain the binary
// runs.
func resolveAuthTokenForTest(t *testing.T, env string, args ...string) (string, error) {
	t.Helper()
	o, _, err := resolveConfig(nil, args, envValues(map[string]string{authTokenEnv: env}))
	if err != nil {
		return "", err
	}
	return o.resolveAuthToken()
}

// parseOptions is resolveConfig with no root argv: the options a bare `aiboxd
// run <args>` would hold, for a test that measures a single value.
func parseOptions(t *testing.T, args ...string) (*options, error) {
	t.Helper()
	o, _, err := resolveConfig(nil, args, envValues(nil))
	return o, err
}

// readFile reads a repository file, failing the test when it is missing. Used
// for the assertions about files this change edits but the Go compiler never
// sees (the Makefile, the conformance driver).
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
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
// The error must NAME the flag, in the same style as requireAsset
// (backend.go:163-171): fail closed, name what is missing.
func TestDaemonRefusesToStartWithoutAnAuthToken(t *testing.T) {
	_, err := resolveAuthTokenForTest(t, "")
	if err == nil {
		t.Fatal("no -auth-token and no " + authTokenEnv + ": startup was allowed. A daemon " +
			"that authenticates nothing must refuse to run, not serve the API to every " +
			"local process")
	}
	for _, want := range []string{"-auth-token", authTokenEnv} {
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
		t.Fatalf("resolveAuthToken with only %s set: %v", authTokenEnv, err)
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
	if err := o.resolveAuthTokenOnlyForAPI(false); err != nil {
		t.Fatalf("a process that serves no HTTP API was made to supply a token: %v", err)
	}
	// And it IS required when the API is served, from the same entry point.
	if err := o.resolveAuthTokenOnlyForAPI(true); err == nil {
		t.Fatal("the API is served and no token was supplied, yet startup was allowed")
	}
}

// --- nothing logs or echoes the token ---------------------------------------

// TestAuthDoesNotLogTheToken: the token must appear in no startup line and no
// error message. The summary is the only startup line that mentions
// configuration, so it is checked by VALUE with a token present.
func TestAuthDoesNotLogTheToken(t *testing.T) {
	const secret = "s3cr3t-token-value-that-must-not-be-printed"
	o, err := parseOptions(t, "-auth-token="+secret, "-backend=real")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The summary now reports where the daemon's credential came FROM, so the
	// token has to be resolved first — and the resolved value must not reach the
	// line either.
	path := filepath.Join(t.TempDir(), "token")
	withTokenPath(t, path)
	token, src, terr := o.resolveStartupToken()
	if terr != nil {
		t.Fatalf("resolveStartupToken: %v", terr)
	}
	if token != secret {
		t.Fatalf("resolveAuthToken = %q, want the supplied %q", token, secret)
	}
	if got := o.summarize(o.newVMIDs(), []string{"203.0.113.9"}, o.authSummary(token, src)); strings.Contains(got, secret) {
		t.Fatalf("the startup summary contains the token: %q", got)
	}
	// The summary must still say auth is ON, or an operator cannot tell from
	// the log that the daemon is protected.
	if got := o.summarize(o.newVMIDs(), []string{"203.0.113.9"}, o.authSummary(token, src)); !strings.Contains(got, authEnabledSummary) {
		t.Errorf("the startup summary %q does not say auth is enabled (%q)", got, authEnabledSummary)
	}
	if strings.Contains(authEnabledSummary, secret) {
		t.Fatalf("authEnabledSummary is the secret: %q", authEnabledSummary)
	}
	// And the summary line's own text: the auth field is where a "helpful" edit
	// would put the value.
	if line := o.authSummary(token, src); strings.Contains(line, secret) {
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
// in `run -h`'s REAL BACKEND section. Both are asserted on the RENDERED page, so
// the rule is still checked where an operator reads it.
func TestTheFlagHelpDoesNotSuggestAnInsecureDefault(t *testing.T) {
	fs := newFlagSet()
	registerFlags(fs)
	f := fs.Lookup(authTokenFlag)
	if f == nil {
		t.Fatal("no -auth-token flag registered")
	}
	if f.DefValue != "" {
		t.Errorf("-auth-token has a non-empty default %q; a default token is a published "+
			"credential", f.DefValue)
	}

	// The OPTIONS line is a phrase; it still names the environment fallback, or
	// an operator with no way to pass argv never learns it exists.
	if !strings.Contains(f.Usage, authTokenEnv) {
		t.Errorf("-auth-token help does not mention %s: %q", authTokenEnv, f.Usage)
	}

	// The marker: -auth-token is required and the page says so.
	rows := optionRowsByFlag(t, renderedHelp(t))
	row, ok := rows[authTokenFlag]
	if !ok {
		t.Fatalf("-%s is not documented on the root page", authTokenFlag)
	}
	if !strings.Contains(row.desc, "(required)") {
		t.Errorf("-%s is required but its OPTIONS entry does not say so: %q",
			authTokenFlag, row.desc)
	}

	// The rule itself: `run -h` states that the daemon refuses to start rather
	// than serve an unauthenticated socket.
	_, runHelp, _ := cli(t, nil, "run", "-h")
	prose := strings.ToLower(sectionBody(t, runHelp, "REAL BACKEND"))
	if !strings.Contains(prose, "refuse") {
		t.Errorf("run -h's REAL BACKEND section does not state the fail-closed rule; the "+
			"marker alone does not tell an operator what happens:\n%s", prose)
	}
}

// --- the server is given the token ------------------------------------------

// TestServeHTTPRefusesAnEmptyToken is the wiring assertion: serveHTTP validates
// BEFORE it binds. A server that listened first and refused later would be
// reachable during the window.
//
// It is written against the entry point rather than a source scan because the
// failure it guards (auth checked after listen) is a behaviour: the refusal must
// come back from serveHTTP with no listener opened. A nil dependency is passed
// deliberately — if the token check ran after the dependencies were touched, the
// test would panic instead of failing cleanly, which is still red.
//
// The real backend and a REAL chroot base are passed here on purpose: with the
// token empty the auth refusal must fire BEFORE the chroot-base lock is taken, so
// no lock file may be created. A reordering that locked first would leave the
// file behind and redden the assertion below.
func TestServeHTTPRefusesAnEmptyToken(t *testing.T) {
	base := t.TempDir()
	err := serveHTTP(nil, "127.0.0.1:0", nil, nil, nil, nil, httpapi.ImageMapSource{},
		app.Deps{}, backendReal, domain.GIDRoot, "", base, nil)
	if err == nil {
		t.Fatal("serveHTTP accepted an empty token and would have bound a listener")
	}
	if !strings.Contains(err.Error(), "-auth-token") {
		t.Fatalf("serveHTTP error %q does not name -auth-token", err)
	}
	if _, statErr := os.Stat(filepath.Join(base, lockFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("serveHTTP created %s before refusing the missing token (stat err %v): the "+
			"auth refusal must come first", lockFileName, statErr)
	}
}

// --- the gate's own wiring --------------------------------------------------

// TestConformanceTargetPassesTheTokenToBothSides is the assertion no Go test
// would otherwise make: `make conformance` starts the daemon and runs live.mjs
// against it, and after this change the daemon needs a token. If the Makefile
// did not pass one, the target would fail at its ready probe; if it passed one
// to the daemon but not to the driver, the run would be Unauthorized end to
// end. Neither is caught by the Go tests, so the two facts the Makefile must
// contain are pinned here.
func TestConformanceTargetPassesTheTokenToBothSides(t *testing.T) {
	src := string(readFile(t, "../../../Makefile"))
	start := strings.Index(src, "\nconformance:")
	if start < 0 {
		t.Fatal("no conformance target in the Makefile")
	}
	end := strings.Index(src[start+1:], "\n# `conformance` proves")
	if end < 0 {
		t.Fatalf("could not delimit the conformance target")
	}
	target := src[start : start+1+end]

	for _, want := range []string{"AIBOXD_AUTH_TOKEN=", "live.mjs"} {
		if !bytes.Contains([]byte(target), []byte(want)) {
			t.Errorf("the conformance target does not mention %q; the daemon now refuses to "+
				"start without a token and the driver must present the same one", want)
		}
	}
	// One occurrence of the token for the daemon and one for the driver (plus the
	// readiness probe, which sends it as a header rather than through this
	// variable). Fewer than two means a side was left unauthenticated.
	if n := strings.Count(target, "AIBOXD_AUTH_TOKEN="); n < 2 {
		t.Errorf("the conformance target sets AIBOXD_AUTH_TOKEN= %d time(s); it must reach "+
			"BOTH the daemon and live.mjs, or one side rejects every request", n)
	}
	if !strings.Contains(target, "Authorization: Bearer") {
		t.Error("the readiness probe does not send Authorization: Bearer; with auth enforced it " +
			"would read the 401 as \"not ready\" and time out")
	}
}

// TestLiveDriverSendsTheTokenThroughTheSDK: live.mjs's assertions are not
// changed, so the token has to reach the wire through the SDK's own `token`
// option. A hand-rolled Authorization header would bypass the client the gate
// exists to exercise.
func TestLiveDriverSendsTheTokenThroughTheSDK(t *testing.T) {
	src := string(readFile(t, "../../../conformance/live.mjs"))
	if !strings.Contains(src, "token,") && !strings.Contains(src, "token:") {
		t.Fatalf("live.mjs no longer passes a token through the SDK client options; the daemon " +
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
