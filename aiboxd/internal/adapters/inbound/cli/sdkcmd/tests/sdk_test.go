package tests

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/sdkcmd"
)

// This file pins `aiboxd sdk latest`, the reporting half of the dependency pin.
//
// WHAT IT IS FOR. `@vercel/sandbox` is the one dependency whose major version is
// a contract: the conformance guest is written against it. The pin lives in
// conformance/package.json (a RANGE) and the exact build in
// conformance/package-lock.json (a RESOLVED version). Those two numbers plus the
// registry's latest answer one question — "is the lockfile behind?" — and the
// answer must be readable WITHOUT node, npm or make on the host.
//
// EVERY INFORMATIONAL CASE EXITS 0. "behind" is a statement about the world, not
// a failure of the command: a CI job that runs this to print a note must not go
// red because upstream published a release. Only a USAGE error (a bad flag) is
// non-zero, and that is the daemon's 2.
//
// The registry is an httptest server in every test here: this suite is offline by
// rule (`make test` must not touch the network), and a real request would make the
// "behind" branch depend on what npm published today.

// sdkFixture writes a package.json/package-lock.json pair into a temp dir and
// returns the dir. The files carry only the fields the command reads, so the
// fixture states exactly what the test depends on.
func sdkFixture(t *testing.T, rangeSpec, resolved string) string {
	t.Helper()
	dir := t.TempDir()
	pkg := `{"dependencies":{"@vercel/sandbox":"` + rangeSpec + `"}}`
	if rangeSpec == "" {
		pkg = `{"dependencies":{}}`
	}
	writeFixture(t, filepath.Join(dir, "package.json"), pkg)

	lock := `{"packages":{"node_modules/@vercel/sandbox":{"version":"` + resolved + `"}}}`
	if resolved == "" {
		lock = `{"packages":{}}`
	}
	writeFixture(t, filepath.Join(dir, "package-lock.json"), lock)
	return dir
}

func writeFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// sdkRegistry starts a stand-in for the npm registry that answers dist-tags.latest
// with latest. It returns the server; its URL is handed to the command.
func sdkRegistry(t *testing.T, latest string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.Write([]byte(`{"dist-tags":{"latest":"` + latest + `"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// sdkRun runs the command with the registry pointed at url and returns the code
// and both streams.
func sdkRun(t *testing.T, dir, url string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = sdkcmd.LatestCmd([]string{"-dir", dir, "-registry", url}, &out, &errb)
	return code, out.String(), errb.String()
}

// TestSDKLatestUpToDate: the lockfile is on the registry's latest → verdict says
// so and the command exits 0.
func TestSDKLatestUpToDate(t *testing.T) {
	dir := sdkFixture(t, "^5.4.0", "5.4.0")
	srv := sdkRegistry(t, "5.4.0")

	code, stdout, stderr := sdkRun(t, dir, srv.URL)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (this is an informational command)\n%s", code, stderr)
	}
	for _, want := range []string{"range", "^5.4.0", "locked", "5.4.0", "latest", "up to date"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output does not mention %q:\n%s", want, stdout)
		}
	}
}

// TestSDKLatestBehind: the lockfile is older than the registry's latest → the
// verdict says "behind", names both versions, and STILL exits 0.
//
// Mutation that makes it red: exiting non-zero on a behind result, which turns a
// note into a CI failure the day upstream publishes.
func TestSDKLatestBehind(t *testing.T) {
	dir := sdkFixture(t, "^5.4.0", "5.4.0")
	srv := sdkRegistry(t, "5.5.0")

	code, stdout, stderr := sdkRun(t, dir, srv.URL)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 even when behind\n%s", code, stderr)
	}
	for _, want := range []string{"behind", "5.4.0", "5.5.0"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("output does not mention %q:\n%s", want, stdout)
		}
	}
}

// TestSDKLatestNetworkFailure: the registry is unreachable → the verdict is
// "unknown", the reason is printed, and the exit is still 0.
//
// The URL points at a closed port (opened and immediately closed), so the failure
// is a real connection refusal rather than a stubbed error.
func TestSDKLatestNetworkFailure(t *testing.T) {
	dir := sdkFixture(t, "^5.4.0", "5.4.0")
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing is listening now

	code, stdout, stderr := sdkRun(t, dir, url)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 on a network failure\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "unknown") {
		t.Errorf("output does not report an unknown latest:\n%s", stdout)
	}
	if !strings.Contains(stdout, "VERDICT:") {
		t.Errorf("output has no VERDICT line:\n%s", stdout)
	}
}

// TestSDKLatestMissingLockfileEntry: package-lock.json has no entry for the
// package → "cannot compare", exit 0. The range alone cannot answer the question.
func TestSDKLatestMissingLockfileEntry(t *testing.T) {
	dir := sdkFixture(t, "^5.4.0", "")
	srv := sdkRegistry(t, "5.4.0")

	code, stdout, stderr := sdkRun(t, dir, srv.URL)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "cannot compare") {
		t.Errorf("output does not report that it cannot compare:\n%s", stdout)
	}
}

// TestSDKLatestFindsTheRepoWithoutDir: with no -dir the command must locate
// conformance/package.json on its own, not assume a working directory.
//
// It runs from the REPO ROOT, where the files are one directory DOWN. That is the
// case an upward-only search cannot answer, and it is where an operator actually
// stands; chdir-ing into conformance/ instead would pass against a search that
// only looked up.
func TestSDKLatestFindsTheRepoWithoutDir(t *testing.T) {
	repo, err := sdkcmd.FindRepoRoot()
	if err != nil {
		t.Skipf("not inside the repository: %v", err)
	}
	pkg := filepath.Join(repo, "conformance", "package.json")
	if _, err := os.Stat(pkg); err != nil {
		t.Skipf("no %s: %v", pkg, err)
	}

	// The registry is a stub, so this stays offline; only the FILE discovery is
	// under test.
	srv := sdkRegistry(t, "0.0.0")

	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatalf("chdir %s: %v", repo, err)
	}
	t.Cleanup(func() { os.Chdir(prev) })

	var out, errb bytes.Buffer
	code := sdkcmd.LatestCmd([]string{"-registry", srv.URL}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 with the tree found by search\n%s", code, errb.String())
	}
	if !strings.Contains(out.String(), "range") || strings.Contains(out.String(), "unknown - no conformance") {
		t.Errorf("did not find conformance/package.json from the repo root:\n%s", out.String())
	}
	if strings.Contains(out.String(), "range   (unknown") {
		t.Errorf("the range was not read, so the tree was not found:\n%s", out.String())
	}
}

// TestConformanceDependencyIsAnExactPin is the reproducibility contract: the
// conformance suite is written against one SDK build, so package.json must name
// it EXACTLY. A caret lets `npm install` move to 5.5.0 on a fresh checkout, and
// every recorded result against 5.4.1 then describes a tree nobody can rebuild.
//
// The pin is asserted through the command's own reader rather than a string match,
// so the test states the rule ("no range operator") and not a spelling; the
// lockfile is asserted to resolve to that same version, because an exact pin with
// a stale lock is still two different installs.
//
// MUTATION: put the caret back -> red on the prefix check. Pin package.json at
// one version and leave the lockfile at another -> red on the equality check.
func TestConformanceDependencyIsAnExactPin(t *testing.T) {
	repo, err := sdkcmd.FindRepoRoot()
	if err != nil {
		t.Skipf("not inside the repository: %v", err)
	}
	dir := filepath.Join(repo, "conformance")
	declared, ok := sdkcmd.SDKRange(filepath.Join(dir, "package.json"))
	if !ok {
		t.Skipf("conformance/package.json has no %s entry", sdkcmd.SDKPackageName)
	}
	for _, op := range []string{"^", "~", ">", "<", "*", "x", "||", " "} {
		if strings.Contains(declared, op) {
			t.Errorf("conformance/package.json pins %s to %q, which is a RANGE (it carries "+
				"%q); the conformance results are only reproducible against one exact version",
				sdkcmd.SDKPackageName, declared, op)
		}
	}
	resolved, ok := sdkcmd.SDKResolved(filepath.Join(dir, "package-lock.json"))
	if !ok {
		t.Skipf("conformance/package-lock.json has no %s entry", sdkcmd.SDKPackageName)
	}
	if resolved != declared {
		t.Errorf("package.json pins %q but package-lock.json resolves %q: two checkouts "+
			"would install two SDKs", declared, resolved)
	}
}
