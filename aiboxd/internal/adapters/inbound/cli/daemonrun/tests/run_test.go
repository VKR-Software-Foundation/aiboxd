package tests

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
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
	for _, name := range []string{options.HTTPEnvName(), options.AuthTokenEnvName(), options.TokenFileEnvName(), options.DNSEnvName(), options.GIDPolicyEnvName(), options.ConfigEnvName()} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// TestClearDaemonEnvCoversHTTPAndTokenFile pins that the local helper unsets
// the address and token-file variables as well as the rest of the chain.
func TestClearDaemonEnvCoversHTTPAndTokenFile(t *testing.T) {
	for _, name := range []string{options.HTTPEnvName(), options.TokenFileEnvName()} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "sentinel")
			clearDaemonEnv(t)
			if got, ok := os.LookupEnv(name); ok && got != "" {
				t.Errorf("clearDaemonEnv left %s=%q set", name, got)
			}
		})
	}
}

func seedFile(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), mode); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

// --- run: the primitive ------------------------------------------------------

// TestRunStillRefusesAMissingAsset pins the pre-existing behaviour through the
// NEW argv shape: a missing required asset on `run` exits 1 with the typed error,
// naming the flag and the path.
//
// MUTATION: a `run` that skips RealAssets. The daemon then starts against a
// -kernel that does not exist and fails on the first boot inside the jailer,
// where the path is chroot-relative and names no flag.
func TestRunStillRefusesAMissingAsset(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "definitely-not-here")
	code, stdout, stderr := cli(t, nil, "run",
		"-backend=real",
		"-jailer="+seedFile(t, dir, "jailer", 0o755),
		"-firecracker="+seedFile(t, dir, "firecracker", 0o755),
		"-kernel="+missing,
		"-rootfs="+seedFile(t, dir, "p1.erofs", 0o644),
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

// lockedBuffer is a bytes.Buffer safe to read while a daemon goroutine writes.
// changed receives a signal after each write so a test can wait for output
// without polling.
type lockedBuffer struct {
	mu   sync.Mutex
	b    bytes.Buffer
	wake chan struct{}
}

func newLockedBuffer() *lockedBuffer { return &lockedBuffer{wake: make(chan struct{}, 1)} }

func (w *lockedBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.b.Write(p)
	w.mu.Unlock()
	if w.wake != nil {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	return n, err
}

func (w *lockedBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func (w *lockedBuffer) changed() <-chan struct{} { return w.wake }

// waitForRunOutput blocks until snapshot contains every want, or fails if the
// daemon exits first or the hang guard expires. wake is signalled whenever the
// observed output changes.
func waitForRunOutput(t *testing.T, done <-chan int, snapshot func() string, wake <-chan struct{}, wants ...string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		got := snapshot()
		all := true
		for _, want := range wants {
			if !strings.Contains(got, want) {
				all = false
				break
			}
		}
		if all {
			return
		}
		select {
		case <-wake:
		case code := <-done:
			t.Fatalf("run exited %d before writing %v; output was %q", code, wants, got)
		case <-timer.C:
			_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
			<-done
			t.Fatalf("run did not write %v within 5s; output was %q", wants, snapshot())
		}
	}
}

func stopRun(t *testing.T, done <-chan int) int {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	select {
	case code := <-done:
		return code
	case <-time.After(5 * time.Second):
		t.Fatal("run did not stop after SIGTERM")
		return -1
	}
}

// TestRunWritesItsStartupReportToTheConfiguredLog is the operator's "what did it
// decide at startup" without a service manager: `run` opens `[log] file` and
// writes the startup summary, sweep line and serving lines there.
//
// MUTATION: ignore [log] file. A run under a shell redirect then writes to the
// redirect and the configured path stays empty, which is a setting that silently
// does nothing.
func TestRunWritesItsStartupReportToTheConfiguredLog(t *testing.T) {
	clearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))

	dir := t.TempDir()
	logPath := filepath.Join(dir, "logs", "aiboxd.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatalf("create log dir: %v", err)
	}
	if err := syscall.Mkfifo(logPath, 0o600); err != nil {
		t.Fatalf("create log fifo: %v", err)
	}
	cfg := testhelp.ConfigFile(t, "backend = \"fake\"\n[log]\nfile = \""+logPath+"\"\n")

	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- daemonrun.Run([]string{
			"-config", cfg,
			"-backend=fake",
			"-http=127.0.0.1:0",
			"-dns=203.0.113.9",
			"-auth-token=test-token",
		}, &out, &errb)
	}()

	// The daemon opens [log] file for writing; opening the FIFO's read end
	// turns the log into an event stream the test can wait on without polling.
	type openResult struct {
		f   *os.File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := os.OpenFile(logPath, os.O_RDONLY, 0)
		opened <- openResult{f, err}
	}()
	var logr *os.File
	select {
	case o := <-opened:
		if o.err != nil {
			t.Fatalf("open the log fifo: %v", o.err)
		}
		logr = o.f
	case code := <-done:
		t.Fatalf("run exited %d before opening its log", code)
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon never opened its configured log file")
	}
	t.Cleanup(func() { _ = logr.Close() })
	logBuf := newLockedBuffer()
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(logBuf, logr)
	}()

	waitForRunOutput(t, done, logBuf.String, logBuf.changed(),
		"backend=fake", "serving the Vercel-compatible API")

	if code := stopRun(t, done); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want 0 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
		t.Fatal("the log fifo never reached EOF after the daemon exited")
	}

	logged := logBuf.String()
	for _, want := range []string{
		"backend=fake",
		"dns=203.0.113.9",
		"auth=bearer-required",
		"startup sweep:",
		"serving the Vercel-compatible API",
		"HTTP server stopped",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("the log %s does not contain %q: %q", logPath, want, logged)
		}
	}
	if strings.Contains(logged, "test-token") {
		t.Errorf("the log leaks the bearer token: %q", logged)
	}
	if errb.Len() != 0 {
		t.Errorf("with [log] file configured, stderr still received output: %q", errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("with [log] file configured, stdout still received output: %q", out.String())
	}
}

// TestRunWritesItsStartupReportToStderrWithoutALogFile: an empty/absent [log]
// file falls back to the inherited stderr writer, and not to stdout.
func TestRunWritesItsStartupReportToStderrWithoutALogFile(t *testing.T) {
	clearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))

	cfg := testhelp.ConfigFile(t, "backend = \"fake\"\n")
	var out bytes.Buffer
	errb := newLockedBuffer()
	done := make(chan int, 1)
	go func() {
		done <- daemonrun.Run([]string{
			"-config", cfg,
			"-backend=fake",
			"-http=127.0.0.1:0",
			"-dns=203.0.113.9",
			"-auth-token=test-token",
		}, &out, errb)
	}()

	waitForRunOutput(t, done, errb.String, errb.changed(),
		"backend=fake", "serving the Vercel-compatible API")
	if code := stopRun(t, done); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want 0 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	if !strings.Contains(errb.String(), "HTTP server stopped") {
		t.Errorf("stderr does not carry the stop line: %q", errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("with no [log] file, stdout received output: %q", out.String())
	}
}

// TestRunFakeDemoWithoutHTTP is `aiboxd run -backend=fake` with no -http: the
// four-verb demo must complete without panicking and prove its invariants on
// the fake backend.
//
// MUTATION: leave invoke.Invocation.CmdDeps nil -> RunExec panics in
// NewRunCommand; leave Stop nil -> the first stop fails with "no use case
// bound"; accept only ErrNotReady after stop -> ErrSandboxStopped is returned as
// an error instead of the typed refusal line; keep the "--" separator in
// DemoExec's Args -> the guest command path is "--".
func TestRunFakeDemoWithoutHTTP(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "run", "-backend=fake", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("run -backend=fake demo exited %d, want %d (stdout %q stderr %q)",
			code, options.ExitOK, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("the demo wrote to stdout: %q; the configured log sink is stderr", stdout)
	}
	for _, want := range []string{
		"backend=fake",
		"dns=192.0.2.53",
		"created sb-1",
		"boot order:",
		"hello",
		`exec "/bin/sh -c true": exit=0`,
		"stopped sb-1: state=stopped",
		"second stop: nil (idempotent)",
		"exec after stop: refused (sandbox is stopped:",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the demo's stderr does not contain %q: %q", want, stderr)
		}
	}
}

// TestRunRefusesMalformedExecLineBeforeCreate: an unterminated quote in -exec
// is refused before any sandbox is created, so the demo cannot print a
// `created ...` line for a command line it cannot parse.
func TestRunRefusesMalformedExecLineBeforeCreate(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "run", "-backend=fake", "-dns=192.0.2.53", "-exec", `/bin/sh -c "unterminated`)
	if code == options.ExitOK {
		t.Fatalf("run with an unterminated quote in -exec exited 0, want non-zero (stdout %q stderr %q)", stdout, stderr)
	}
	if strings.Contains(stderr, "created ") || strings.Contains(stdout, "created ") {
		t.Errorf("run created a sandbox before refusing the malformed -exec (stdout %q stderr %q)", stdout, stderr)
	}
	for _, want := range []string{"unterminated", "double"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the refusal does not mention %q: %q", want, stderr)
		}
	}
}

// TestRunHelpPrintsUsageAndExitsZero: `run` itself must answer -h/-help/--help
// with the run page on stdout and exit 0, not treat the flag as unknown.
func TestRunHelpPrintsUsageAndExitsZero(t *testing.T) {
	for _, flag := range []string{"-h", "-help", "--help"} {
		t.Run(flag, func(t *testing.T) {
			clearDaemonEnv(t)
			var out, errb bytes.Buffer
			code := daemonrun.Run([]string{flag}, &out, &errb)
			if code != options.ExitOK {
				t.Fatalf("run %s exited %d (stdout %q stderr %q), want 0", flag, code, out.String(), errb.String())
			}
			if !strings.Contains(out.String(), "aiboxd run") {
				t.Errorf("run %s stdout does not carry the run page: %q", flag, out.String())
			}
			if errb.Len() != 0 {
				t.Errorf("run %s wrote to stderr: %q", flag, errb.String())
			}
		})
	}
}
