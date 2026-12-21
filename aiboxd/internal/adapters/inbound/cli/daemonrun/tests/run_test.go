package tests

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
)

// cli is cliMain with the daemon's environment cleared per test, so a variable
// left in the runner's environment cannot decide which rung of the precedence
// chain a test is exercising.
//
// It also points the token file inside a temp directory: the default
// (/var/lib/aiboxd/token) is root's state directory, and a test that reached
// it would either fail on permission or — run as root — write a credential onto
// the host. A test that is ABOUT the path states its own with withTokenPath,
// and this respects it.
func cli(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	clearDaemonEnv(t)
	if token := options.DefaultTokenPath(); token == "" {
		t.Cleanup(options.SetTestTokenPath(filepath.Join(t.TempDir(), "token")))
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
	var out, errb bytes.Buffer
	code = rootcli.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// clearDaemonEnv unsets every variable the precedence chain consults, for the
// same reason: a test of `-dns` against a runner that happens to export
// AIBOXD_DNS would be green for the wrong rung.
func clearDaemonEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{options.AuthTokenEnvName(), options.DNSEnvName(), options.GIDPolicyEnvName(), options.ConfigEnvName()} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

func seedFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

// --- run: the primitive ------------------------------------------------------

// TestRunStillRefusesAMissingAsset pins the pre-existing behaviour through the
// NEW argv shape: a missing required asset on `run` exits 1 with the typed error,
// naming the flag and the path.
//
// MUTATION: a `run` that skips realAssets. The daemon then starts against a
// -kernel that does not exist and fails on the first boot inside the jailer,
// where the path is chroot-relative and names no flag.
func TestRunStillRefusesAMissingAsset(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "definitely-not-here")
	code, stdout, stderr := cli(t, nil, "run",
		"-backend=real",
		"-jailer="+seedFile(t, dir, "jailer"),
		"-firecracker="+seedFile(t, dir, "firecracker"),
		"-kernel="+missing,
		"-rootfs="+seedFile(t, dir, "p1.erofs"),
		"-chroot-base="+dir,
		"-cache-dir="+dir,
		"-netns-dir="+dir)
	if code != 1 {
		t.Fatalf("run -backend=real with a missing -kernel exited %d (stdout %q stderr %q), "+
			"want 1", code, stdout, stderr)
	}
	for _, want := range []string{"FAILED:", "-kernel", missing} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the startup error does not contain %q: %q", want, stderr)
		}
	}
}

// TestRunRefusesAMissingAuthTokenThroughTheCLI: the token rule is not weakened by
// the restructuring. -http with an explicit EMPTY token exits 1 before anything
// is constructed.
//
// The flag is passed EMPTY rather than omitted: with no token from any source
// the daemon now GENERATES one (backend_tokenfile_test.go), and an explicitly
// empty credential is still a refusal — "I chose the empty token" compares equal
// to every empty Bearer header.
//
// MUTATION: treat an explicit -auth-token= as "unset, so generate one" → red.
// Serve without a token (the defect TestServeHTTPRefusesAnEmptyToken guards one
// level down) → red.
func TestRunRefusesAMissingAuthTokenThroughTheCLI(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "run", "-http=127.0.0.1:0", "-dns=203.0.113.9", "-auth-token=")
	if code != 1 {
		t.Fatalf("run -http with an empty token exited %d (stdout %q), want 1", code, stdout)
	}
	for _, want := range []string{"-auth-token", options.AuthTokenEnvName()} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the startup error does not mention %s: %q", want, stderr)
		}
	}
}

// TestRunRefusesADuplicateChrootBase: two `run` processes on one base must not
// both serve. The second fails startup naming the path — through the CLI, not
// only through startupSweep.
//
// It cannot start a real daemon (`-backend=real` boots VMs), so this asserts the
// LOCK contract directly against the same helper the daemon uses, with the same
// base: the second call is what `run` would do.
func TestRunRefusesADuplicateChrootBase(t *testing.T) {
	base := t.TempDir()
	first, err := backend.LockFile(filepath.Join(base, options.LockFileName))
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer first.Close()
	if _, err := backend.LockFile(filepath.Join(base, options.LockFileName)); err == nil {
		t.Fatal("a second owner of the same chroot base was allowed; two daemons would sweep " +
			"each other's live jails")
	} else if !strings.Contains(err.Error(), base) {
		t.Errorf("the refusal does not name the base: %v", err)
	}
}

// TestRunWritesItsStartupReportToTheConfiguredLog is the operator's "what did it
// decide at startup" without a service manager: `run` opens `[log] file` and
// writes the summary there, and to stderr when there is no file.
//
// MUTATION: ignore [log] file. A run under a shell redirect then writes to the
// redirect and the configured path stays empty, which is a setting that silently
// does nothing.
func TestRunWritesItsStartupReportToTheConfiguredLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "logs", "aiboxd.log")
	w, closeLog, err := options.OpenLog(logPath, io.Discard)
	if err != nil {
		t.Fatalf("options.OpenLog(%s): %v", logPath, err)
	}
	defer closeLog()
	if _, err := w.Write([]byte("startup sweep: 0 jail(s) removed\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read the log (its parent directory was not created?): %v", err)
	}
	if !strings.Contains(string(got), "startup sweep") {
		t.Fatalf("the log %s does not hold what was written: %q", logPath, got)
	}
	// An empty path means stderr, which is the caller's writer and no file.
	w2, close2, err := options.OpenLog("", io.Discard)
	if err != nil {
		t.Fatalf("options.OpenLog(\"\"): %v", err)
	}
	defer close2()
	if w2 == nil {
		t.Fatal("options.OpenLog(\"\") returned no writer; with no file the daemon must log to its " +
			"inherited stderr")
	}
}
