package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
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
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	for name, value := range env {
		t.Setenv(name, value)
	}
	// -config "" disables discovery so a host /etc/aiboxd/config.toml cannot
	// leak into the test.
	args = append([]string{"-config", ""}, args...)
	var out, errb bytes.Buffer
	code = rootcli.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// clearDaemonEnv unsets every variable the precedence chain consults, for the
// same reason: a test of `-dns` against a runner that happens to export
// AIBOXD_DNS would be green for the wrong rung.
func clearDaemonEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{options.AuthTokenEnvName(), options.DNSEnvName(), options.GIDPolicyEnvName(), options.ConfigEnvName(), options.HTTPEnvName(), options.TokenFileEnvName()} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// realAssetArgs is a -backend=real configuration whose four assets and two paths
// all exist, so a test that is about something ELSE (a lock, a listener) is not
// failed by a missing file. base is the chroot base and the directory the seeds are
// written into; cache-dir is pointed at it too.
func realAssetArgs(t *testing.T, base string) []string {
	t.Helper()
	seed := func(name string, mode os.FileMode) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte("x"), mode); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
		return p
	}
	return []string{
		"-backend=real",
		"-jailer=" + seed("jailer", 0o755),
		"-firecracker=" + seed("firecracker", 0o755),
		"-kernel=" + seed("vmlinux", 0o644),
		"-rootfs=" + seed("rootfs", 0o644),
		"-chroot-base=" + base,
		"-cache-dir=" + base,
	}
}

// configFile writes cfg into a temp file and returns its path. The file is 0600
// because it may hold the token.
func configFile(t *testing.T, cfg string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// --- 6. status ---------------------------------------------------------------

// TestStatusExitsNonZeroWithoutALock: no lock file at all is "not running".
//
// MUTATION: always exit 0. A status that cannot fail is a status that cannot be
// used in a readiness check.
func TestStatusExitsNonZeroWithoutALock(t *testing.T) {
	base := t.TempDir()
	code, stdout, stderr := cli(t, nil, "status", "-backend=real", "-chroot-base="+base)
	if code == 0 {
		t.Fatalf("status exited 0 with no daemon (stdout=%q)", stdout)
	}
	if !strings.Contains(stdout, "not running") {
		t.Errorf("status did not say it is not running: %q", stdout)
	}
	if !strings.Contains(stderr, "FAILED:") {
		t.Errorf("a non-zero status did not explain itself on stderr: %q", stderr)
	}
}

// TestStatusReportsAHeldLockAsRunning: a lock held by another process is a
// RUNNING daemon. The holder is found through /proc/<pid>/fd, which is the only
// way to name the owner of a flock: the lock file is never written, so there is
// no pid inside it to read.
//
// MUTATION: probe with LOCK_EX — which FAILS while the lock is held and would be
// read as "free" — or don't probe at all. The assertion on the holder's pid is
// what makes the probe real rather than a stat of the file's existence.
func TestStatusReportsAHeldLockAsRunning(t *testing.T) {
	base := t.TempDir()
	held, err := os.OpenFile(filepath.Join(base, options.LockFileName), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	// -backend=real is what makes status EXPECT a daemon, and a real backend must
	// find its assets: seed them, so a failure here is the LOCK's and not an
	// asset's. The point of the test is the exit code the lock decides.
	realArgs := realAssetArgs(t, base)
	args := append([]string{"status"}, realArgs...)
	code, stdout, stderr := cli(t, nil, args...)
	if !strings.Contains(stdout, "held by pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("status did not name the lock holder (this process, %d):\n%s\n%s",
			os.Getpid(), stdout, stderr)
	}
	if code != 0 {
		t.Fatalf("status exited %d while the lock IS held: %q %q", code, stdout, stderr)
	}
}

// TestStatusReportsAStaleLockFile: the lock FILE existing proves nothing — it is
// created once and outlives the daemon. Only the flock's state does.
//
// MUTATION: decide by os.Stat of the lock path. A crash, a kill -9 and a clean
// shutdown all leave the file behind, so every one of those would read as
// "running" forever.
func TestStatusReportsAStaleLockFile(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, options.LockFileName), nil, 0o644); err != nil {
		t.Fatalf("seed a leftover lock file: %v", err)
	}
	code, stdout, _ := cli(t, nil, "status", "-backend=real", "-chroot-base="+base)
	if code == 0 {
		t.Fatalf("status reported a leftover lock FILE as a running daemon: %q", stdout)
	}
	if !strings.Contains(stdout, "stale") {
		t.Errorf("status did not call the leftover file stale: %q", stdout)
	}
}

// TestStatusIsReadOnly: status must not create or modify anything. It is the
// command an operator runs when something is wrong, on the directory they are
// trying to diagnose.
//
// MUTATION: reuse startupSweep (whose lockFile O_CREATEs the file) or MkdirAll
// the chroot base. Both write to a base that may be a read-only mount, and both
// change the state being inspected.
func TestStatusIsReadOnly(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "sentinel"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	before := listDir(t, base)

	cli(t, nil, "status", "-backend=real", "-chroot-base="+base)

	after := listDir(t, base)
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("status changed %s: before=%v after=%v", base, before, after)
	}
}

// TestStatusReportsMissingAssetsWithoutFailingToReport: with -backend=real every
// missing asset is REPORTED by name and the exit code is non-zero. Reporting is
// the point: `run` refuses on the first missing asset and never says which of the
// others are also missing.
func TestStatusReportsMissingAssetsWithoutFailingToReport(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "jail")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	code, stdout, _ := cli(t, nil, "status",
		"-backend=real",
		"-chroot-base="+base,
		"-jailer="+filepath.Join(dir, "no-jailer"),
		"-firecracker="+filepath.Join(dir, "no-firecracker"),
		"-kernel="+filepath.Join(dir, "no-kernel"),
		"-rootfs="+filepath.Join(dir, "no-rootfs"),
		"-cache-dir="+base,
		"-netns-dir="+base)
	if code == 0 {
		t.Fatalf("status exited 0 with every asset absent: %q", stdout)
	}
	for _, want := range []string{"-jailer", "-firecracker", "-kernel", "-rootfs"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("status did not report %s as a missing asset:\n%s", want, stdout)
		}
	}
}

// TestStatusNamesTheBackendAndConfigPath: "which backend" and "which config file"
// are the two questions a status is asked after a restart. An empty -config is
// reported as such, because that is itself the answer.
func TestStatusNamesTheBackendAndConfigPath(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")
	code, stdout, _ := cli(t, nil, "status", "-config", path)
	if code != 0 {
		t.Fatalf("status -config %s exited %d: %q", path, code, stdout)
	}
	if !strings.Contains(stdout, "fake") {
		t.Errorf("status did not name the backend from the file: %q", stdout)
	}
	if !strings.Contains(stdout, path) {
		t.Errorf("status did not name the config path: %q", stdout)
	}

	code, stdout, _ = cli(t, nil, "status")
	if code != 0 {
		t.Fatalf("status with no -config exited %d", code)
	}
	if !strings.Contains(stdout, "(none)") {
		t.Errorf("status did not say there is no config file: %q", stdout)
	}
}

// TestStatusReportsTheNetNSDirAsFirstRunNotAsMissing: the netns dir absent is
// information, not a fault. It is created on first use.
//
// MUTATION: report it as a missing asset — the first-run error this change
// removes, reappearing in the diagnostic.
func TestStatusReportsTheNetNSDirAsFirstRunNotAsMissing(t *testing.T) {
	dir := t.TempDir()
	code, stdout, _ := cli(t, nil, "status", "-backend=fake",
		"-netns-dir="+filepath.Join(dir, "absent"))
	if code != 0 {
		t.Fatalf("status -backend=fake exited %d: %q", code, stdout)
	}
	if !strings.Contains(stdout, "netns-dir") {
		t.Errorf("status did not report the netns dir: %q", stdout)
	}
	// The point of the row: absent is "absent (run creates it on first use)",
	// not a fault. A status that reports it as MISSING reds here.
	if !strings.Contains(stdout, "absent") || !strings.Contains(stdout, "first use") {
		t.Errorf("status reports the netns dir as a fault rather than as first-run "+
			"information: %q", stdout)
	}
}

// TestStatusQuietPrintsNothingAndKeepsTheExitCode is the --quiet contract: the
// exit code is the whole answer, and stdout is empty so a script can use it
// without parsing.
//
// MUTATION: print the report anyway → red on the stdout assertion. Return 0
// unconditionally → red, because a requested listener that is not accepting must
// still fail.
func TestStatusQuietPrintsNothingAndKeepsTheExitCode(t *testing.T) {
	// A healthy configuration: the fake backend with no listener has nothing to
	// own, so it exits 0.
	code, stdout, _ := cli(t, nil, "status", "--quiet", "-backend=fake")
	if stdout != "" {
		t.Errorf("status --quiet printed to stdout: %q", stdout)
	}
	if code != options.ExitOK {
		t.Errorf("status --quiet on a healthy configuration exited %d, want 0", code)
	}

	// An unhealthy one: -http asks for a listener, so one must be accepting.
	code, stdout, _ = cli(t, nil, "status", "--quiet", "-backend=fake", "-http=127.0.0.1:1")
	if stdout != "" {
		t.Errorf("status --quiet printed to stdout on a failing check: %q", stdout)
	}
	if code == options.ExitOK {
		t.Error("status --quiet exited 0 while a requested listener was not accepting")
	}
}
