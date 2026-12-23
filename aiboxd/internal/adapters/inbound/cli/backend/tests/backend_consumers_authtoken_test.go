package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// This file is the CONSUMER half of the bearer-token gate.
//
// backend_authtoken_test.go pins the daemon: -auth-token, its environment
// fallback, and the refusal to start without one. That is only half the change.
// Enforcing a credential on the wire makes every existing client that sent a
// hardcoded dummy FAIL, and the failure is a 401 raised from inside the SDK at
// the first request — which reads as a broken server, not a missing variable.
//
// The two sources asserted here are the ones the Go compiler never sees:
//
//	conformance/guest.mjs        `make conformance-guest`
//	demo/agent-loop/main.mjs     `make agent-demo`
//
// Both hardcoded `token: "dummy-token-not-a-jwt"` before this, and their
// Makefile targets passed only AIBOXD_URL. Those are source facts, so they are
// pinned as source facts rather than by starting a daemon.

// consumerTokenEnv is the ONE variable all three tools read. It is asserted
// equal to the daemon's own constant, not to a literal: if the daemon's variable
// is ever renamed, this test fails instead of the operator discovering that the
// docs and the tools disagree.
var consumerTokenEnv = options.AuthTokenEnvName()

// sourceForConsumer reads a repository source and strips its `//` comments, so
// the assertions below are about what the file DOES. Without this, the
// explanatory comment that mentions `token: "dummy-token-not-a-jwt"` (the one
// that says the literal was removed) would satisfy the "must not hardcode" check
// and the test would pass on the very defect it exists to catch.
func sourceForConsumer(t *testing.T, path string) string {
	t.Helper()
	var code []string
	for _, line := range strings.Split(string(readFileTest(t, path)), "\n") {
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		code = append(code, line)
	}
	return strings.Join(code, "\n")
}

// TestEveryToolTakesTheTokenFromTheEnvironment is the shared contract: one
// variable, named the same as the daemon's, read by every client.
func TestEveryToolTakesTheTokenFromTheEnvironment(t *testing.T) {
	tools := map[string]string{
		"conformance/live.mjs":     "../../../../../../../conformance/live.mjs",
		"conformance/guest.mjs":    "../../../../../../../conformance/guest.mjs",
		"demo/agent-loop/main.mjs": "../../../../../../../demo/agent-loop/main.mjs",
	}
	for name, path := range tools {
		code := sourceForConsumer(t, path)
		if !strings.Contains(code, consumerTokenEnv) {
			t.Errorf("%s does not read %s, so it cannot send the credential the daemon checks",
				name, consumerTokenEnv)
		}
		if strings.Contains(code, "dummy-token-not-a-jwt") {
			t.Errorf("%s still hardcodes the old dummy token; the daemon now compares the "+
				"presented token to the configured one and answers 401 to anything else", name)
		}
	}
}

// TestConformanceGuestFailsFastWithoutAToken: an unset variable must be a usage
// error naming it, before any sandbox is created — the same shape as the
// existing missing-AIBOXD_URL refusal, which exits 2.
func TestConformanceGuestFailsFastWithoutAToken(t *testing.T) {
	src := string(readFileTest(t, "../../../../../../../conformance/guest.mjs"))

	// The refusal must name the variable and exit with the usage status.
	if !bytes.Contains([]byte(src), []byte("AIBOXD_AUTH_TOKEN=<token>")) {
		t.Error("the guest.mjs usage line does not show AIBOXD_AUTH_TOKEN=<token>; an operator " +
			"reading only the usage would never learn the variable exists")
	}

	// Position: the check has to run before anything is created. Comparing
	// indices is enough — there is exactly one occurrence of each in the file.
	tokenCheck := strings.Index(src, "const token = process.env."+consumerTokenEnv)
	if tokenCheck < 0 {
		t.Fatalf("guest.mjs does not resolve the token from %s", consumerTokenEnv)
	}
	firstCreate := strings.Index(src, "await mustCreate(")
	if firstCreate >= 0 && tokenCheck > firstCreate {
		t.Error("guest.mjs resolves the token AFTER it starts creating sandboxes; a missing " +
			"token must fail before anything is created")
	}
	if i := strings.Index(src[tokenCheck:], "process.exit(2)"); i < 0 {
		t.Error("the missing-token path in guest.mjs does not exit 2, which is the status the " +
			"missing-AIBOXD_URL path already uses for a usage error")
	}
}

// TestGuestAssertionsAreUnchanged: threading a credential is not
// allowed to weaken or drop a guest fact.
//
// The five facts (kernel release, guest-not-host kernel, this argv ran, the
// write persisted across execs, boot_id differs between two boots) are pinned by
// their distinguishing literals.
func TestGuestAssertionsAreUnchanged(t *testing.T) {
	src := string(readFileTest(t, "../../../../../../../conformance/guest.mjs"))
	for _, want := range []string{
		`const KERNEL_RELEASE = "6.18.62"`,
		`const SYSNAME = "Linux"`,
		`const HOST_KERNEL_MARKERS = ["microsoft", "wsl"]`,
		`const PERSIST_PATH = "/aiboxd-writable-probe"`,
		`const BOOT_ID = "/proc/sys/kernel/random/boot_id"`,
		`a per-boot value cannot repeat across two boots`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("guest.mjs lost %q; this change may only thread a token", want)
		}
	}
	// The pinned SDK is part of the contract: swapping it would make every
	// assertion above a different assertion. The pin is EXACT in package.json (a
	// caret there lets `npm install` move on a fresh checkout, so a result recorded
	// against one build describes a tree nobody can rebuild — that rule is stated
	// by TestConformanceDependencyIsAnExactPin) and options.ResolveConfig in the lockfile, so
	// both are checked here, and they must agree.
	//
	// The VERSION is read from package.json rather than written here: a bump that
	// edits both files consistently is a legitimate change, and a literal in this
	// test would fail it for no reason while still catching the case that matters,
	// which is the two files disagreeing.
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(readFileTest(t, "../../../../../../../conformance/package.json"), &pkg); err != nil {
		t.Fatalf("conformance/package.json is not valid JSON: %v", err)
	}
	pin := pkg.Dependencies["@vercel/sandbox"]
	if pin == "" {
		t.Fatal("conformance/package.json no longer depends on @vercel/sandbox")
	}
	if strings.ContainsAny(pin, "^~<>=*|") {
		t.Errorf("conformance/package.json pins @vercel/sandbox to %q; the pin must be exact so a recorded result describes a rebuildable tree", pin)
	}
	var lock struct {
		Packages map[string]struct {
			Version  string `json:"version"`
			Resolved string `json:"resolved"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(readFileTest(t, "../../../../../../../conformance/package-lock.json"), &lock); err != nil {
		t.Fatalf("conformance/package-lock.json is not valid JSON: %v", err)
	}
	entry, ok := lock.Packages["node_modules/@vercel/sandbox"]
	if !ok {
		t.Fatal("conformance/package-lock.json has no node_modules/@vercel/sandbox entry")
	}
	if entry.Version != pin {
		t.Errorf("conformance/package-lock.json resolves @vercel/sandbox to %q but package.json pins %q; the two must agree", entry.Version, pin)
	}
	if !strings.Contains(entry.Resolved, "sandbox-"+pin+".tgz") {
		t.Errorf("conformance/package-lock.json resolves @vercel/sandbox from %q, which is not the %q tarball", entry.Resolved, pin)
	}
}

// TestAgentDemoFailsFastWithoutAToken: the demo is the tool an operator runs
// interactively, so a 401 from inside the SDK is the worst failure shape it can
// have — it looks like the sandbox is broken. The variable must be required up
// front and named in the message.
func TestAgentDemoFailsFastWithoutAToken(t *testing.T) {
	src := string(readFileTest(t, "../../../../../../../demo/agent-loop/main.mjs"))

	tokenCheck := strings.Index(src, "let AIBOXD_TOKEN = ")
	if tokenCheck < 0 {
		t.Fatalf("the demo no longer declares an AIBOXD_TOKEN that redact() can close over")
	}
	if !strings.Contains(src[tokenCheck:], consumerTokenEnv) {
		t.Fatalf("the demo's AIBOXD_TOKEN is not options.ResolveConfig from %s", consumerTokenEnv)
	}
	if !strings.Contains(src[tokenCheck:], "AIBOXD_AUTH_TOKEN") {
		t.Error("the demo's missing-token refusal does not name the variable in its message")
	}
	// Before the SDK client is built, and before the sandbox is created.
	for _, later := range []string{"const sandboxOpts", "await Sandbox.create("} {
		if i := strings.Index(src, later); i >= 0 && tokenCheck > i {
			t.Errorf("the demo resolves the token after %q; a missing token must fail before the "+
				"client is used", later)
		}
	}
	if !strings.Contains(src[tokenCheck:], "process.exit(2)") {
		t.Error("the demo's missing-token path does not exit 2, which the missing-AIBOXD_URL " +
			"path already uses for a usage error")
	}
}

// TestTheDemoNeverPrintsTheToken: the token is as sensitive as the model key in
// this program — it is the credential for a root-owned control plane. The key has
// a redaction path and a post-hoc assertion; the token must have the same, or a
// token echoed by an SDK error body would print verbatim.
func TestTheDemoNeverPrintsTheToken(t *testing.T) {
	src := string(readFileTest(t, "../../../../../../../demo/agent-loop/main.mjs"))

	if !strings.Contains(src, "split(AIBOXD_TOKEN)") {
		t.Error("redact() does not include the sandbox token; an SDK error echoing the " +
			"Authorization value would print it verbatim")
	}
	if !strings.Contains(src, "output.includes(AIBOXD_TOKEN)") {
		t.Error("the demo has no final assertion that the sandbox token is absent from its " +
			"output; every other secret in this file is proven absent, not just redacted-hopefully")
	}
}

// TestGuestMakefileTargetThreadsTheToken: `conformance-guest` and `agent-demo`
// do not start a server, so they cannot supply a default token — the daemon they
// talk to already has one. They must PASS THE OPERATOR'S VALUE THROUGH, and a
// target that invents a default would present a credential the daemon was never
// started with.
func TestGuestMakefileTargetThreadsTheToken(t *testing.T) {
	src := string(readFileTest(t, "../../../../../../../Makefile"))

	for _, tc := range []struct{ target, script string }{
		{"\nconformance-guest:", "guest.mjs"},
		{"\nagent-demo:", "main.mjs"},
	} {
		start := strings.Index(src, tc.target)
		if start < 0 {
			t.Fatalf("no %s target in the Makefile", strings.TrimSpace(tc.target))
		}
		// The target ends at the next blank line followed by a non-recipe line,
		// or at the next top-level "#" comment. Both targets are short and
		// self-contained, so the next comment block or a known later marker is
		// a safe delimiter.
		rest := src[start+1:]
		end := len(rest)
		for _, marker := range []string{"\ntest:", "\n# internal/Adapters/artifacts", "\nfmt:", "\n# The LLM tool loop"} {
			if i := strings.Index(rest, marker); i >= 0 && i < end {
				end = i
			}
		}
		target := rest[:end]

		if !strings.Contains(target, tc.script) {
			t.Fatalf("%s does not run %s", strings.TrimSpace(tc.target), tc.script)
		}
		if !strings.Contains(target, consumerTokenEnv+"=") {
			t.Errorf("%s does not pass %s through; the daemon it talks to requires it and "+
				"every request would be 401", strings.TrimSpace(tc.target), consumerTokenEnv)
		}
		if !strings.Contains(target, "$$"+consumerTokenEnv) {
			t.Errorf("%s does not forward the caller's value of %s; a target must not replace "+
				"the operator's credential with one of its own", strings.TrimSpace(tc.target), consumerTokenEnv)
		}
		if strings.Contains(target, "-auth-token") && strings.Contains(target, "conformance-local-token") {
			t.Errorf("%s invents a token; it does not start a daemon, so it must use the "+
				"operator's", strings.TrimSpace(tc.target))
		}
	}
}

// TestTheTrimmedTokenIsNotAContradiction is the review's medium finding, as a
// test: a driver that TRIMS what it sends, talking to a daemon that compares
// VERBATIM, turns a whitespace-only mistake into a startup success followed by a
// 401 on every request.
//
// The resolution chosen is to stop trimming on the client side and say so, rather
// than to reject whitespace in the daemon: the daemon already documents that it
// errors on a whitespace-only token (options/auth/auth.go ResolveAuthToken) and returns
// anything else verbatim, and the client's job is to send exactly what it was
// given. A comment recording that is required, because otherwise the next reader
// "harmonises" the two sides back into the mismatch.
func TestTheTrimmedTokenIsNotAContradiction(t *testing.T) {
	for _, path := range []string{
		"../../../../../../../conformance/live.mjs",
		"../../../../../../../conformance/guest.mjs",
		"../../../../../../../demo/agent-loop/main.mjs",
	} {
		src := string(readFileTest(t, path))
		if strings.Contains(src, "AIBOXD_AUTH_TOKEN?.trim()") {
			t.Errorf("%s trims %s but the daemon compares it verbatim (aiboxd "+
				"options/auth/auth.go ResolveAuthToken): a padded token would pass the "+
				"usage check and then 401 every request", path, consumerTokenEnv)
		}
	}
}
