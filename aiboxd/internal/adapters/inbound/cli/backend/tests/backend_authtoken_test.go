package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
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
	o, err := parseOptions(t, "-auth-token="+secret, "-backend=real")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The summary now reports where the daemon's credential came FROM, so the
	// token has to be options.ResolveConfig first — and the options.ResolveConfig value must not reach the
	// line either.
	path := filepath.Join(t.TempDir(), "token")
	withTokenPath(t, path)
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

// TestConformanceTargetPassesTheTokenToBothSides is the assertion no Go test
// would otherwise make: `make conformance` starts the daemon and runs live.mjs
// against it, and after this change the daemon needs a token. If the Makefile
// did not pass one, the target would fail at its ready probe; if it passed one
// to the daemon but not to the driver, the run would be Unauthorized end to
// end. Neither is caught by the Go tests, so the two facts the Makefile must
// contain are pinned here.
func TestConformanceTargetPassesTheTokenToBothSides(t *testing.T) {
	b, err := os.ReadFile("../../../../../../../Makefile")
	if err != nil {
		t.Fatalf("read Makefile: %v", err)
	}
	src := string(b)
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
	// The header may be spelled with or without a space after the colon (the
	// curl form "Authorization: Bearer" or the node form Authorization:"Bearer ");
	// both must carry the Authorization header and the Bearer scheme. Check only
	// the probe's non-comment code: an inline comment that mentions the header
	// must not satisfy this assertion on its own.
	var probeLines []string
	for _, line := range strings.Split(target, "\n") {
		if strings.Contains(line, "node:http") {
			probeLines = append(probeLines, line)
		}
	}
	if len(probeLines) == 0 {
		for _, line := range strings.Split(target, "\n") {
			if strings.Contains(line, "Authorization") {
				probeLines = append(probeLines, line)
			}
		}
	}
	if len(probeLines) == 0 {
		t.Fatal("no readiness probe line (node:http or Authorization) found in the conformance target")
	}
	probe := strings.Join(probeLines, "\n")
	probe = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(probe, " ")
	probe = regexp.MustCompile(`(?m)(^|\s)//[^\n]*`).ReplaceAllString(probe, "$1")
	if !regexp.MustCompile(`Authorization["']?\s*:\s*["']?\s*Bearer\s+`).MatchString(probe) {
		t.Error("the readiness probe does not send Authorization: Bearer; with auth enforced it " +
			"would read the 401 as \"not ready\" and time out")
	}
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
