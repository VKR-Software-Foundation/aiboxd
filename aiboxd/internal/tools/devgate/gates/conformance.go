package gates

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"aiboxd/internal/tools/devgate/gates/proc"
)

// Conformance runs `make conformance`, end to end, without make: preflight Node,
// build the daemon, start it on an ephemeral port against a written config, wait
// for the API to answer, run the unit suite and then the live SDK driver.
//
// THE DRIVER'S EXIT CODE IS THE COMMAND'S. Everything else — the build, the
// readiness poll, the unit suite — fails earlier and with its own message,
// because a driver run against a daemon that never started proves nothing.
func Conformance(opts ConformanceOptions, stdout, stderr io.Writer) int {
	// 1. Dependencies, before anything is built: a missing node is a one-line
	// failure, not a build that succeeds and then cannot run.
	fmt.Fprintln(stdout, "conformance-deps")
	if code := conformanceDeps(opts, stdout, stderr); code != 0 {
		return code
	}
	if err := os.MkdirAll(filepath.Join(opts.Root, opts.DirConformance), 0o755); err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return 1
	}

	port, err := freePort()
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: could not pick a free port: %v\n", err)
		return 1
	}
	tmpdir, err := CreateTempDir(opts.TempBase)
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return 1
	}
	// CLEANUP IS ON EVERY PATH: this defer runs for a success return, a failure
	// return and a panic. The signal path below reaches the same cleanup by
	// shutting the daemon down and letting this defer remove the directory.
	defer os.RemoveAll(tmpdir)

	bin := filepath.Join(tmpdir, "aiboxd")
	logPath := filepath.Join(tmpdir, "server.log")
	cfgPath := filepath.Join(tmpdir, "config.toml")

	fmt.Fprintf(stdout, "building aiboxd -> %s\n", bin)
	goDir := filepath.Join(opts.Root, opts.DirAiboxd)
	if code, err := run(goDir, stdout, stderr, opts.Go, "build",
		"-ldflags", opts.Ldflags, "-o", bin, "./cmd/aiboxd"); err != nil {
		fmt.Fprintf(stderr, "FAILED: build: %v\n", err)
		return 1
	} else if code != 0 {
		fmt.Fprintf(stderr, "FAILED: build exited %d\n", code)
		return code
	}

	if err := os.WriteFile(cfgPath, []byte(ConfigTOML(port, logPath)), 0o600); err != nil {
		fmt.Fprintf(stderr, "FAILED: write config: %v\n", err)
		return 1
	}
	url := ConformanceURL(port)
	fmt.Fprintf(stdout, "starting aiboxd on %s (config %s)\n", url, cfgPath)

	daemon, err := startDaemon(bin, cfgPath, logPath)
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		dumpLog(logPath, stderr)
		return 1
	}
	defer daemon.kill()

	// A signal mid-run still kills the daemon and leaves the exit code to the
	// caller: the temp dir is this function's defer, and the daemon is the only
	// other thing that would otherwise outlive the process.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		if _, ok := <-sigs; ok {
			daemon.kill()
		}
	}()

	client := &http.Client{Timeout: time.Second}
	ready, died := proc.PollReady(client, SandboxesURL(port), ConformanceToken, daemon.alive, time.Sleep)
	if died {
		fmt.Fprintln(stderr, "FAILED: aiboxd exited before it served (see log below)")
		dumpLog(logPath, stderr)
		return 1
	}
	if !ready {
		fmt.Fprintf(stderr, "FAILED: aiboxd did not answer GET /v2/sandboxes within 15s (%d probes)\n", proc.ProbeAttempts)
		dumpLog(logPath, stderr)
		return 1
	}
	fmt.Fprintf(stdout, "aiboxd ready (pid %d)\n\n", daemon.pid)

	fmt.Fprintln(stdout, "conformance unit suite (npm test)")
	// The glob is expanded HERE, by the same rule the shell applies, because
	// node's --test takes paths and a literal `*.test.mjs` would match nothing.
	// Expanding it in-process keeps the gate identical to `node --test
	// *.test.mjs` without depending on a shell being present.
	confDir := filepath.Join(opts.Root, opts.DirConformance)
	unitFiles, err := filepath.Glob(filepath.Join(confDir, "*.test.mjs"))
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: list the conformance unit suite: %v\n", err)
		return 1
	}
	if len(unitFiles) == 0 {
		fmt.Fprintf(stderr, "FAILED: no *.test.mjs in %s; the unit suite would pass vacuously\n", confDir)
		return 1
	}
	code, err := run(confDir, stdout, stderr, opts.Node, append([]string{"--test"}, unitFiles...)...)
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: conformance unit suite: %v\n", err)
		return 1
	}
	if code != 0 {
		fmt.Fprintf(stderr, "FAILED: conformance unit suite exited %d\n", code)
		return code
	}
	fmt.Fprintln(stdout)

	// The driver reads the URL and token from the environment, exactly as the
	// Makefile passes them, and its exit code is returned unchanged.
	code, err = runEnv(confDir, stdout, stderr,
		[]string{"AIBOXD_URL=" + url, "AIBOXD_AUTH_TOKEN=" + ConformanceToken},
		opts.Node, liveDriverPath(confDir))
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: live driver: %v\n", err)
		return 1
	}
	return code
}

// daemon is a started daemon and the two things needed to be sure it is gone.
type daemon struct {
	cmd  *exec.Cmd
	pid  int
	done chan struct{}
	err  error
}

// startDaemon starts `aiboxd -config <cfg> run` with the harness token in its
// environment, and reaps it in the background so kill never leaves a zombie.
func startDaemon(bin, cfgPath, logPath string) (*daemon, error) {
	cmd := proc.Command(bin, "-config", cfgPath, "run")
	cmd.Env = append(os.Environ(), "AIBOXD_AUTH_TOKEN="+ConformanceToken)
	// The daemon writes its own log through its `[log] file` setting, so this
	// only has to not swallow an early panic before logging is wired.
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		cmd.Stdout = f
		cmd.Stderr = f
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start aiboxd: %w", err)
	}
	d := &daemon{cmd: cmd, pid: cmd.Process.Pid, done: make(chan struct{})}
	go func() {
		d.err = cmd.Wait()
		close(d.done)
	}()
	return d, nil
}

// alive reports whether the daemon process is still running.
func (d *daemon) alive() bool {
	select {
	case <-d.done:
		return false
	default:
		return true
	}
}

// kill terminates the daemon and waits for the reaper. It is safe to call twice,
// which it is: the defer and the signal handler both may.
func (d *daemon) kill() {
	if d.cmd == nil || d.cmd.Process == nil {
		return
	}
	if d.alive() {
		_ = d.cmd.Process.Kill()
	}
	<-d.done
}

// conformanceDeps is `make conformance-deps`: node present, node >= NodeMin, and
// @vercel/sandbox resolvable from the conformance directory, installing it with
// `npm ci` when it is not.
func conformanceDeps(opts ConformanceOptions, stdout, stderr io.Writer) int {
	confDir := filepath.Join(opts.Root, opts.DirConformance)
	if code, err := run("", io.Discard, io.Discard, opts.Node, "--version"); err != nil || code != 0 {
		fmt.Fprintf(stderr, "FAILED: '%s' not found; conformance requires Node >=%s (see conformance/README.md)\n",
			opts.Node, NodeMin)
		return 1
	}
	ver, err := output(opts.Node, "--version")
	if err != nil || !nodeMeetsFloor(ver, NodeMin) {
		fmt.Fprintf(stderr, "FAILED: conformance requires Node >=%s, found %s (see conformance/README.md)\n",
			NodeMin, ver)
		return 1
	}
	// A bare `node -e import(...)` probe: the module either resolves from
	// conformance/node_modules or it does not.
	probe, err := runEnv(confDir, io.Discard, io.Discard, nil, opts.Node,
		"--input-type=module", "-e", `import("@vercel/sandbox").catch(()=>process.exit(1))`)
	if err == nil && probe == 0 {
		return 0
	}
	if code, err := run("", io.Discard, io.Discard, opts.Npm, "--version"); err != nil || code != 0 {
		fmt.Fprintf(stderr, "FAILED: '%s' not found; it is needed to install %s/node_modules (see conformance/README.md)\n",
			opts.Npm, opts.DirConformance)
		return 1
	}
	fmt.Fprintf(stdout, "installing %s dependencies (npm ci)\n", opts.DirConformance)
	if code, err := run(confDir, stdout, stderr, opts.Npm, "ci", "--no-audit", "--no-fund"); err != nil || code != 0 {
		fmt.Fprintf(stderr, "FAILED: npm ci in %s failed; check network/registry access, then run 'cd %s && npm ci' manually (see conformance/README.md)\n",
			opts.DirConformance, opts.DirConformance)
		return 1
	}
	return 0
}

// runEnv is run with extra environment entries appended to the current one.
func runEnv(dir string, stdout, stderr io.Writer, env []string, name string, args ...string) (int, error) {
	cmd := proc.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	return proc.RunStreamed(cmd, stdout, stderr)
}

// output runs name with args and returns its trimmed stdout, or the error that
// stopped it. It is for the version probes, which print one line.
func output(name string, args ...string) (string, error) {
	cmd := proc.Command(name, args...)
	out, err := cmd.Output()
	return string(out), err
}

// dumpLog copies the daemon's log to stderr so a failure carries its evidence.
func dumpLog(path string, stderr io.Writer) {
	b, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "(no daemon log: %v)\n", err)
		return
	}
	fmt.Fprintf(stderr, "--- %s ---\n%s--- end log ---\n", path, string(b))
}

// firstNonZero maps a (code, err) pair whose err is already reported to an exit
// code: the process's own when it exited, 1 when the code was 0 anyway.
func firstNonZero(code int) int {
	if code == 0 {
		return 1
	}
	return code
}
