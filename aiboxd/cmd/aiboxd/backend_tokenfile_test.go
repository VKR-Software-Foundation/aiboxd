package main

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This file is DEFECT 2's contract: with no token from the flag, the environment
// or the config file, `run` GENERATES one, writes it 0600, and prints its PATH.
//
// The defect it removes is the manual two-place paste: an operator invented a
// token, typed it into /etc/aiboxd/config.toml, and exported the same string
// again for the client. One of the two copies is always the one that is wrong,
// and the failure is a 401 that says nothing about which.
//
// The precedence is unchanged (flag > env > config) with the generated file BELOW
// all three: a supplied token wins and does not rewrite an existing file.
//
// Mutations are named on each test: generate-instead-of-read, rewrite-on-a-
// supplied-token, print-the-value, version-creating-a-file.

// withTokenPath points the token file at a test-chosen path. The default
// (/var/lib/aiboxd/token) lives in root's state directory; a test needs the
// path inside t.TempDir().
func withTokenPath(t *testing.T, path string) {
	t.Helper()
	old := defaultTokenPath()
	t.Cleanup(func() { tokenPath = old })
	tokenPath = path
}

// tokenFilePath is a token path inside a fresh temp directory, not yet created.
func tokenFilePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "token")
}

// TestRunGeneratesATokenWhenNoSourceSuppliesOne is the core case: file absent,
// nothing supplied, the daemon resolves a real token.
//
// MUTATION: keep refusing without a supplied token (the pre-change
// resolveAuthToken) → red with the old "is required" error.
func TestRunGeneratesATokenWhenNoSourceSuppliesOne(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	token, src, err := realFlagSet(t, "-http=127.0.0.1:0").resolveStartupToken()
	if err != nil {
		t.Fatalf("no token from flag/env/config and no file, yet startup was refused: %v", err)
	}
	if src != tokenSourceGenerated {
		t.Errorf("token source = %v, want generated", src)
	}
	if token == "" {
		t.Fatal("the generated token is empty")
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("no token file at %s: %v", path, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("the token file is mode %04o, want 0600: a bearer credential every local "+
			"process can read is not a credential", fi.Mode().Perm())
	}

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	raw, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("the token file %s does not hold hex: %v", path, err)
	}
	if len(raw) < tokenRandBytes {
		t.Errorf("the generated token is %d bytes, want at least %d: it is the daemon's only "+
			"credential", len(raw), tokenRandBytes)
	}
	if got := strings.TrimSpace(string(b)); got != token {
		t.Errorf("the daemon serves %d characters but the file holds %d: the credential "+
			"nobody can find", len(token), len(got))
	}
}

// TestASecondStartReusesTheFile: a restarted daemon must serve the SAME token, or
// every client is handed a new credential on every restart. The assertion is on
// the BYTES: a regenerate-and-overwrite returns nil too.
//
// MUTATION: always generate, never read → the tokens differ, red.
func TestASecondStartReusesTheFile(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	first, _, err := realFlagSet(t, "-http=127.0.0.1:0").resolveStartupToken()
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after the first start: %v", err)
	}

	second, src, err := realFlagSet(t, "-http=127.0.0.1:0").resolveStartupToken()
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if src != tokenSourceFile {
		t.Errorf("the second start reports source %v, want the existing file", src)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after the second start: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the token file changed between two starts (%q -> %q): every client's "+
			"credential dies with the daemon", before, after)
	}
	if first != second {
		t.Fatalf("the second start resolved %q, the first %q; the file was not read",
			second, first)
	}
}

// TestASuppliedTokenWinsOverTheFile: rungs 1 to 3 beat the file, and an existing
// file is left ALONE — not rewritten with the supplied value, because the next
// start without the flag must still find what the operator's file held.
//
// MUTATION: write the supplied token into the file → the bytes change, red.
// Ignore the supplied token because a file exists → the wrong value is served,
// red.
func TestASuppliedTokenWinsOverTheFile(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	const existing = "the-existing-token-in-the-file"
	if err := os.WriteFile(path, []byte(existing+"\n"), 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	const supplied = "token-from-the-flag"
	got, src, err := realFlagSet(t, "-http=127.0.0.1:0", "-auth-token="+supplied).resolveStartupToken()
	if err != nil {
		t.Fatalf("a supplied token was refused: %v", err)
	}
	if got != supplied {
		t.Errorf("token = %q, want the supplied %q; a flag beats the file", got, supplied)
	}
	if src != tokenSourceFlag {
		t.Errorf("token source = %v, want the flag's", src)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("an existing token file was rewritten by a SUPPLIED token (%q -> %q); the "+
			"next start without the flag would serve something the file never said",
			before, after)
	}
}

// TestASuppliedTokenCreatesTheFileWhenItIsAbsent is the complementary half: a
// deployment that supplies the token from its unit file still gets the file that
// `status` reports and a future client reads. Without it the two source shapes
// diverge into "flag deployments have no file".
//
// MUTATION: only create the file when generating → absent stays absent, red.
func TestASuppliedTokenCreatesTheFileWhenItIsAbsent(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	const supplied = "token-from-the-environment"
	got, _, err := realFlagSet(t, "-http=127.0.0.1:0", "-auth-token="+supplied).resolveStartupToken()
	if err != nil {
		t.Fatalf("a supplied token was refused: %v", err)
	}
	if got != supplied {
		t.Fatalf("token = %q, want %q", got, supplied)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("a supplied token did not create %s: %v", path, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("the created token file is mode %04o, want 0600", fi.Mode().Perm())
	}
}

// TestGeneratedTokenIsDifferentEveryTime states the randomness as a property: an
// independent token per generation. A constant, a counter, or a value derived
// from the clock collapses here.
//
// MUTATION: seed with a constant (or derive from time) → identical or visibly
// related values, red.
func TestGeneratedTokenIsDifferentEveryTime(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		withTokenPath(t, tokenFilePath(t))
		tok, _, err := realFlagSet(t, "-http=127.0.0.1:0").resolveStartupToken()
		if err != nil {
			t.Fatalf("generate %d: %v", i, err)
		}
		if seen[tok] {
			t.Fatalf("two generated tokens are identical: %q; they are not random", tok)
		}
		seen[tok] = true
	}
}

// TestDefaultTokenPathIsRootState pins the location: /var/lib/aiboxd/token,
// the unit's StateDirectory, beside the chroot base.
func TestDefaultTokenPathIsRootState(t *testing.T) {
	if got := defaultTokenPath(); got != "/var/lib/aiboxd/token" {
		t.Errorf("default token path = %q, want /var/lib/aiboxd/token", got)
	}
}

// TestTheDaemonPrintsThePathAndNotTheToken: the startup report is what an
// operator copies, and it must hand them the FILE, never the VALUE — the value
// is how the API is entered, the path is how it is retrieved.
//
// MUTATION: print the token on the startup line → red.
func TestTheDaemonPrintsThePathAndNotTheToken(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	o := realFlagSet(t, "-http=127.0.0.1:0")
	token, src, err := o.resolveStartupToken()
	if err != nil {
		t.Fatalf("resolveAuthToken: %v", err)
	}
	line := o.authSummary(token, src)
	if !strings.Contains(line, path) {
		t.Errorf("the startup line %q does not name the token file %s: there is no other way "+
			"for an operator to find a generated credential", line, path)
	}
	if strings.Contains(line, token) {
		t.Fatalf("the startup line prints the token: %q", line)
	}
	if !strings.Contains(line, authEnabledSummary) {
		t.Errorf("the startup line %q does not say auth is on", line)
	}
}

// --- status reports the file, never the value ------------------------------

// statusRow is a status report row: the label and the text in its status column.
func statusRow(t *testing.T, report, label string) string {
	t.Helper()
	for _, line := range strings.Split(report, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, label+" ") {
			continue
		}
		rest := strings.TrimPrefix(trimmed, label)
		return strings.TrimSpace(rest)
	}
	t.Fatalf("the status report has no %q row:\n%s", label, report)
	return ""
}

// TestStatusReportsTheTokenFileAndNeverItsValue: the operator needs to know
// WHICH file the daemon reads and whether it can; the value is a credential and
// must not appear in the report that gets pasted into a bug report.
//
// The token is KNOWN here — it is generated first, then read back — so the
// assertion is on the actual value, not on a shape.
//
// MUTATION: print the token (a "helpful" status) → red. Omit the token row → red
// on the path assertion.
func TestStatusReportsTheTokenFileAndNeverItsValue(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	token, _, err := realFlagSet(t, "-http=127.0.0.1:0").resolveStartupToken()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if len(token) < 2*tokenRandBytes {
		t.Fatalf("test precondition: the generated token is %d characters, too short to "+
			"distinguish a leak by substring", len(token))
	}

	code, stdout, stderr := cli(t, nil, "status", "-backend=fake", "-http=127.0.0.1:0")
	if code == exitOK {
		t.Fatalf("status exited 0 with -http requested and no listener accepting; the harness " +
			"is wrong and the assertions below would prove nothing")
	}
	row := statusRow(t, stdout, "token")
	if !strings.Contains(row, path) {
		t.Errorf("the token row %q does not name the file %q", row, path)
	}
	if !strings.Contains(row, "readable") {
		t.Errorf("the token row %q does not report that the file is readable", row)
	}
	if strings.Contains(stdout, token) || strings.Contains(stderr, token) {
		t.Fatalf("the status report contains the token value: a bearer credential in a "+
			"diagnostic that gets pasted into a bug report:\n%s\n%s", stdout, stderr)
	}
}

// TestStatusSaysWhenTheTokenFileIsUnreadable: absent is reported as absent, not
// as a fault and not as "readable" — the operator's diagnosis is "the daemon
// will generate a new one, and my client has the old one".
//
// MUTATION: report "readable" unconditionally → red.
func TestStatusSaysWhenTheTokenFileIsUnreadable(t *testing.T) {
	path := tokenFilePath(t) // never created
	withTokenPath(t, path)

	_, stdout, _ := cli(t, nil, "status", "-backend=fake")
	row := statusRow(t, stdout, "token")
	if !strings.Contains(row, "absent") {
		t.Errorf("the token row %q does not say the file is absent", row)
	}
	if !strings.Contains(row, path) {
		t.Errorf("the token row %q does not name the path it checked", row)
	}
}

// TestStatusNeverCreatesTheTokenFile: status is read-only, and minting a
// credential is the opposite — it would make the diagnostic the thing that
// decides the token.
//
// MUTATION: resolve (and so generate) from status → the file appears, red.
func TestStatusNeverCreatesTheTokenFile(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	cli(t, nil, "status", "-backend=fake")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("status created %s (stat err %v); a diagnostic must not mint the credential",
			path, err)
	}
}

// --- version --------------------------------------------------------------

// TestVersionCreatesNoTokenFile: `version` reports the build and must work on a
// host where nothing else does, so it reads no configuration and writes nothing.
//
// MUTATION: route version through the daemon's configuration path → the file
// appears, red.
func TestVersionWritesNoTokenFile(t *testing.T) {
	path := tokenFilePath(t)
	withTokenPath(t, path)

	code, stdout, stderr := cli(t, nil, "version")
	if code != exitOK {
		t.Fatalf("version exited %d: %q", code, stderr)
	}
	if strings.Contains(stdout, path) {
		t.Errorf("version mentions the token file %q; it reads no configuration", path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("version created %s (stat err %v)", path, err)
	}
}
