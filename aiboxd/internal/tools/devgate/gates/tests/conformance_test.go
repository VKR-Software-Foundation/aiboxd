package tests

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/tools/devgate/gates"
	"aiboxd/internal/tools/devgate/gates/proc"
)

// fakeProcess is one recorded spawn: what was asked for.
type fakeProcess struct {
	name string
	args []string
}

// recorder is a SetCommand replacement that records every spawn and answers with
// a real `sh -c exit <code>` helper, so Run/Start/Wait stay honest.
type recorder struct {
	spawned []fakeProcess
	// exitFor decides a spawn's exit code; nil means 0.
	exitFor func(name string, args []string) int
	// override lets a test answer a specific spawn with a different command.
	override func(name string, args []string) (*exec.Cmd, bool)
}

func (r *recorder) command(name string, args ...string) *exec.Cmd {
	r.spawned = append(r.spawned, fakeProcess{name: name, args: args})
	if r.override != nil {
		if cmd, ok := r.override(name, args); ok {
			return cmd
		}
	}
	// `node --version` is READ, not just checked: the deps preflight parses it.
	if filepath.Base(name) == "node" && len(args) == 1 && args[0] == "--version" {
		return exec.Command("/bin/sh", "-c", "echo v26.5.0")
	}
	code := 0
	if r.exitFor != nil {
		code = r.exitFor(name, args)
	}
	return exec.Command("/bin/sh", "-c", "exit "+strconv.Itoa(code))
}

// TestConformanceConfigBytesAreExact pins the config file byte for byte
// (Makefile:162). The daemon parses this file, so a stray space is a startup
// failure at gate time rather than at review time.
func TestConformanceConfigBytesAreExact(t *testing.T) {
	got := gates.ConfigTOML(45678, "/tmp/x/server.log")
	want := "backend = \"fake\"\n" +
		"http = \"127.0.0.1:45678\"\n" +
		"dns = [\"192.0.2.53\"]\n" +
		"\n" +
		"[log]\n" +
		"file = \"/tmp/x/server.log\"\n"
	if got != want {
		t.Errorf("ConfigTOML() =\n%q\nwant\n%q", got, want)
	}
}

// TestConformanceConstantsMatchTheMakefile pins the values the daemon and the
// driver must agree on.
func TestConformanceConstantsMatchTheMakefile(t *testing.T) {
	if gates.ConformanceToken != "conformance-local-token-not-a-secret" {
		t.Errorf("ConformanceToken = %q, want the Makefile:140 literal", gates.ConformanceToken)
	}
	if gates.ConformanceDNS != "192.0.2.53" {
		t.Errorf("ConformanceDNS = %q, want the Makefile:132 value", gates.ConformanceDNS)
	}
	if gates.NodeMin != "22.19.0" {
		t.Errorf("NodeMin = %q, want Makefile:20", gates.NodeMin)
	}
	if proc.ProbeAttempts != 150 {
		t.Errorf("ProbeAttempts = %d, want 150 (Makefile:168)", proc.ProbeAttempts)
	}
	if proc.ProbeInterval != 100*time.Millisecond {
		t.Errorf("ProbeInterval = %v, want the Makefile's `sleep 0.1`", proc.ProbeInterval)
	}
}

// TestPollStopsOnTwoHundred: the poll accepts only 200 and stops the moment it
// sees one, without waiting out the remaining attempts.
func TestPollStopsOnTwoHundred(t *testing.T) {
	var hits int
	srv := newTestServer(t, func(w http.ResponseWriter) {
		hits++
		if hits < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	ready, died := proc.PollReady(srv.Client(), srv.URL+"/v2/sandboxes",
		gates.ConformanceToken, func() bool { return true }, func(time.Duration) {})
	if !ready || died {
		t.Fatalf("PollReady() = (%v, %v), want (true, false)", ready, died)
	}
	if hits != 3 {
		t.Errorf("server saw %d probes, want 3: the poll did not stop on the first 200", hits)
	}
}

// TestPollFailsAfter150Attempts: a server that never answers 200 exhausts the
// bound, and the poll reports not-ready after exactly 150 probes.
func TestPollFailsAfter150Attempts(t *testing.T) {
	var hits int
	srv := newTestServer(t, func(w http.ResponseWriter) {
		hits++
		w.WriteHeader(http.StatusUnauthorized)
	})

	ready, died := proc.PollReady(srv.Client(), srv.URL+"/v2/sandboxes",
		gates.ConformanceToken, func() bool { return true }, func(time.Duration) {})
	if ready || died {
		t.Fatalf("PollReady() = (%v, %v), want (false, false)", ready, died)
	}
	if hits != proc.ProbeAttempts {
		t.Errorf("server saw %d probes, want %d", hits, proc.ProbeAttempts)
	}
}

// TestPollSendsTheBearerToken pins the header: the daemon answers 401 without
// it, so an unauthenticated probe would time out against a healthy server.
func TestPollSendsTheBearerToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	proc.PollReady(srv.Client(), srv.URL, "tok", func() bool { return true }, func(time.Duration) {})
	if got != "Bearer tok" {
		t.Errorf("Authorization = %q, want %q", got, "Bearer tok")
	}
}

// TestPollStopsWhenTheDaemonDies: a dead daemon is reported on the NEXT probe
// rather than after the full bound, so the caller can dump the log at once.
func TestPollStopsWhenTheDaemonDies(t *testing.T) {
	var hits int
	srv := newTestServer(t, func(w http.ResponseWriter) {
		hits++
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	calls := 0
	ready, died := proc.PollReady(srv.Client(), srv.URL+"/v2/sandboxes",
		gates.ConformanceToken, func() bool { calls++; return calls < 2 }, func(time.Duration) {})
	if ready || !died {
		t.Fatalf("PollReady() = (%v, %v), want (false, true)", ready, died)
	}
	if hits > 2 {
		t.Errorf("probing continued after the daemon died: %d probes", hits)
	}
}

// TestConformanceEarlyDeathDumpsLog: a daemon that exits before serving fails the
// command with the poll's message AND copies its log to stderr.
func TestConformanceEarlyDeathDumpsLog(t *testing.T) {
	root := t.TempDir()
	mkRepo(t, root)

	rec := &recorder{exitFor: func(name string, _ []string) int {
		if filepath.Base(name) == "aiboxd" {
			return 1
		}
		return 0
	}}
	defer proc.SetCommand(rec.command)()

	var stdout, stderr bytes.Buffer
	code := gates.Conformance(conformanceOpts(root), &stdout, &stderr)
	if code == 0 {
		t.Fatalf("Conformance() = 0, want a failure (stdout %q)", stdout.String())
	}
	if !strings.Contains(stderr.String(), "exited before it served") {
		t.Errorf("stderr does not report the early death:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "end log") {
		t.Errorf("stderr does not include the daemon log dump:\n%s", stderr.String())
	}
}

// TestConformanceCleansUpOnBothPaths: the temp directory is gone after a failed
// run, which is the `trap cleanup EXIT` contract.
func TestConformanceCleansUpOnBothPaths(t *testing.T) {
	root := t.TempDir()
	base := t.TempDir()
	mkRepo(t, root)

	rec := &recorder{exitFor: func(name string, _ []string) int {
		if filepath.Base(name) == "aiboxd" {
			return 1
		}
		return 0
	}}
	defer proc.SetCommand(rec.command)()

	var stdout, stderr bytes.Buffer
	if code := gates.Conformance(conformanceOptsWithTemp(root, base), &stdout, &stderr); code == 0 {
		t.Fatalf("Conformance() = 0, want a failure")
	}
	assertEmptyDir(t, base)
}

// TestConformanceReturnsTheDriversExitCode runs the harness against a REAL
// listening server standing in for the daemon, and asserts that the exit code is
// the driver's (42), unchanged by the harness.
//
// The listener is the point: the poll must pass for the driver to be reached at
// all, and a fake process cannot answer HTTP. Nothing leaves 127.0.0.1.
func TestConformanceReturnsTheDriversExitCode(t *testing.T) {
	root := t.TempDir()
	base := t.TempDir()
	mkRepo(t, root)

	// Serve on a kernel-assigned port, and tell the harness to use it.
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

	// The daemon "process" is `cat`, which stays alive and is killed by the
	// harness's cleanup; the driver exits 42.
	rec := &recorder{override: func(name string, args []string) (*exec.Cmd, bool) {
		if filepath.Base(name) == "aiboxd" {
			return exec.Command("/bin/sh", "-c", "exec cat"), true
		}
		return nil, false
	}}
	rec.exitFor = func(name string, args []string) int {
		for _, a := range args {
			if strings.HasSuffix(a, "live.mjs") {
				return 42
			}
		}
		return 0
	}
	defer proc.SetCommand(rec.command)()

	var stdout, stderr bytes.Buffer
	code := gates.Conformance(conformanceOptsWithTemp(root, base), &stdout, &stderr)
	if code != 42 {
		t.Fatalf("Conformance() = %d, want the driver's 42\nstdout:\n%s\nstderr:\n%s",
			code, stdout.String(), stderr.String())
	}
	assertEmptyDir(t, base)
}

// conformanceOpts is the harness's inputs rooted at an existing repo.
func conformanceOpts(root string) gates.ConformanceOptions {
	return conformanceOptsWithTemp(root, "")
}

func conformanceOptsWithTemp(root, base string) gates.ConformanceOptions {
	return gates.ConformanceOptions{
		Go:             "go",
		Node:           "node",
		Npm:            "npm",
		Ldflags:        "-X x=y",
		Root:           root,
		DirAiboxd:      "aiboxd",
		DirConformance: "conformance",
		TempBase:       base,
	}
}

// mkRepo writes the minimum tree the harness reads: aiboxd/ and conformance/
// with one unit-test file and the driver, so the glob and the driver step have
// something real to name.
func mkRepo(t *testing.T, root string) {
	t.Helper()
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
}

// newTestServer is an httptest server whose handler is the supplied body.
func newTestServer(t *testing.T, body func(w http.ResponseWriter)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body(w)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// assertEmptyDir asserts dir has no entries left, which is the cleanup contract.
func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("temp dir %s still holds %v after the run", dir, names)
	}
}
