package tests

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"aiboxd/internal/domain/sandbox"
)

// TestSandboxReadOnlyVerbsWireNothing is the read-only contract: list and get
// read the in-process repo and nothing else, and help prints a page, so none of
// them may resolve a resolver, an asset tree or a backend. Wiring one would make
// a read fail on the host's resolv.conf (a systemd-resolved stub-only host
// REFUSES the system list) and would run the real backend's preflight for a verb
// that never boots a VM. stop is NOT one of them: it tears down a machine, so it
// wires the backend — see TestSandboxStopAnswersAnUnknownNameFromTheRepo.
//
// The assertions are on the two seams: svdeps.GroupDeps (the production resolver,
// which is svdeps.Open) and svdeps.GroupRepo. The repo seam is installed so
// the verbs still have a repo to read; the wiring seam must never be reached.
//
// MUTATION: route list or get through svdeps.GroupDeps again -> red on the wired
// flag. Make help resolve deps -> red on its page.
func TestSandboxReadOnlyVerbsWireNothing(t *testing.T) {
	for _, verb := range []string{"list", "get", "help"} {
		t.Run(verb, func(t *testing.T) {
			prevDeps, prevRepo := svdeps.GroupDeps, svdeps.GroupRepo
			t.Cleanup(func() { svdeps.GroupDeps, svdeps.GroupRepo = prevDeps, prevRepo })

			wired, repoRead := false, false
			svdeps.GroupDeps = func(*options.Options) (*sandbox.Deps, error) {
				wired = true
				return nil, errors.New("a read-only verb resolved the backend")
			}
			svdeps.GroupRepo = func() *sandbox.Repo {
				repoRead = true
				return sandbox.NewRepo()
			}

			args := []string{"sandbox-dev", verb}
			if verb == "get" {
				args = append(args, "sb-missing")
			}
			code, stdout, stderr := runSandbox(t, args...)

			if wired {
				t.Fatalf("sandbox %s resolved a backend; it must wire nothing "+
					"(stderr %q)", verb, stderr)
			}
			// An EMPTY repo is the deterministic answer: list is an empty list and
			// get is the named not-found. Neither is a wiring error, so neither may
			// be exit 1 with a FAILED line about resolv.conf.
			switch verb {
			case "list":
				if code != options.ExitOK || stdout != "" {
					t.Fatalf("list on an empty repo = exit %d, stdout %q; want exit 0 and no "+
						"rows (stderr %q)", code, stdout, stderr)
				}
				if !strings.Contains(stderr, "this process") {
					t.Errorf("list's empty-repo note does not explain the boundary: %q", stderr)
				}
			case "get":
				if code != options.ExitFail {
					t.Fatalf("get on an empty repo exited %d, want %d (stdout %q stderr %q)",
						code, options.ExitFail, stdout, stderr)
				}
				if !strings.Contains(stderr, "sb-missing") {
					t.Errorf("get does not name the sandbox it could not find: %q", stderr)
				}
			case "help":
				if code != options.ExitOK || !strings.Contains(stdout, "COMMANDS") {
					t.Fatalf("help = exit %d, stdout names no COMMANDS block (stderr %q)",
						code, stderr)
				}
				if repoRead {
					t.Error("help read the in-process repo; a page needs no sandbox")
				}
			}
		})
	}
}

// TestSandboxReadOnlyVerbsIgnoreTheHostResolver is the user-visible half of that
// contract: with NO -dns and a resolv.conf that names only the systemd stub,
// list still answers. dnsServerList is read through its documented seam, so this
// does not depend on the test host's /etc/resolv.conf, and the seeded contents
// are the ones the system resolver list REFUSES, so a list that resolves a
// resolver here cannot pass.
//
// MUTATION: have list call svdeps.Open -> red, because the forced resolver
// failure becomes a FAILED line.
func TestSandboxReadOnlyVerbsIgnoreTheHostResolver(t *testing.T) {
	resolvConf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(resolvConf, []byte("nameserver 127.0.0.53\n"), 0o644); err != nil {
		t.Fatalf("seed resolv.conf: %v", err)
	}

	prevRepo := svdeps.GroupRepo
	t.Cleanup(func() { svdeps.GroupRepo = prevRepo })
	svdeps.GroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }
	// The resolver derivation is a PARAMETER, so the host this test states is
	// handed to the seam rather than by moving a package variable.
	prevResolv := svdeps.ResolvConfPath
	t.Cleanup(func() { svdeps.ResolvConfPath = prevResolv })
	svdeps.ResolvConfPath = func() string { return resolvConf }
	prevFallback := svdeps.ResolvFallbackPath
	t.Cleanup(func() { svdeps.ResolvFallbackPath = prevFallback })
	svdeps.ResolvFallbackPath = func() string { return filepath.Join(t.TempDir(), "resolv.conf") }

	code, stdout, stderr := runSandbox(t, "sandbox-dev", "list")
	if code != options.ExitOK || stdout != "" {
		t.Fatalf("list with no usable resolver = exit %d, stdout %q; want exit 0 and no rows "+
			"(stderr %q)", code, stdout, stderr)
	}
	if strings.Contains(stderr, "FAILED:") {
		t.Errorf("list reported a resolver failure for a verb that resolves nothing: %q", stderr)
	}
}

// TestSandboxRealBackendRefusedForEveryMachineVerb pins the refusal to the verbs
// that reach a machine — create, exec and stop — so none of them can reach the
// real asset preflight or a real adapter set on a -backend=real command line. The
// verbs that wire nothing (list, get, help) take -backend=real as a flag they
// never act on and answer from their own source; refusing those would be noise,
// and permitting a machine verb would be the leak.
//
// MUTATION: exempt `stop` from the refusal -> red, and the host then sees
// RealAssets() and backend.Open(real) for `sandbox stop`. Refuse `list` -> red,
// because a verb that wires nothing has nothing to refuse.
func TestSandboxRealBackendRefusedForEveryMachineVerb(t *testing.T) {
	prevDeps, prevRepo := svdeps.GroupDeps, svdeps.GroupRepo
	t.Cleanup(func() { svdeps.GroupDeps, svdeps.GroupRepo = prevDeps, prevRepo })
	wired := false
	svdeps.GroupDeps = func(*options.Options) (*sandbox.Deps, error) {
		wired = true
		return nil, errors.New("a refused verb resolved the backend")
	}
	svdeps.GroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }

	for _, verb := range root.VerbNames() {
		args := []string{"sandbox-dev", verb, "-backend=real"}
		switch verb {
		case "exec":
			args = append(args, "sb-1", "--", "/bin/true")
		case "get", "stop":
			args = append(args, "sb-1")
		}
		code, stdout, stderr := runSandbox(t, args...)
		if !svdeps.NeedsRealBackend(verb) {
			if code == options.ExitUsage {
				t.Errorf("sandbox %s -backend=real was REFUSED (%q); it wires nothing and "+
					"answers from its own source", verb, stderr)
			}
			continue
		}
		if code != options.ExitUsage {
			t.Errorf("sandbox %s -backend=real exited %d, want %d (stdout %q stderr %q)",
				verb, code, options.ExitUsage, stdout, stderr)
		}
		if !strings.Contains(stderr, "-backend="+options.BackendReal) {
			t.Errorf("sandbox %s -backend=real does not name the refused backend: %q",
				verb, stderr)
		}
	}
	if wired {
		t.Error("a -backend=real verb reached the backend resolver")
	}
}

// THE IN-PROCESS GROUP REFUSES -backend=real for EVERY verb that boots, runs or
// tears down a machine (create, exec, stop), and it refuses BEFORE anything is
// wired. The reason is stated on the helpers below: the jailer is Setsid, so a
// VMM outlives the CLI that spawned it, and the group's repo is process-local, so
// no later `sandbox` invocation could stop it. A verb that only reads the
// in-process repo (list, get) or prints a page (help) wires nothing.
//
// MUTATION: delete the pre-wiring refusal from svdeps.NeedsRealBackend or
// svinvoke.New -> red, because the resolver below is never reached and
// the refusal names neither the daemon verbs nor the fake backend. Move the
// refusal AFTER svdeps.GroupRepo() -> red, because the repo resolver is reached.
func TestSandboxRefusesTheRealBackendBeforeWiring(t *testing.T) {
	for _, verb := range []string{"create", "exec", "stop"} {
		t.Run(verb, func(t *testing.T) {
			want := svdeps.RealBackendRefusal(verb)
			if !strings.Contains(want.Error(), "-backend="+options.BackendReal) {
				t.Errorf("the refusal does not name -backend=%s: %v", options.BackendReal, want)
			}

			prevDeps, prevRepo := svdeps.GroupDeps, svdeps.GroupRepo
			prevHook := svdeps.CreateHook
			t.Cleanup(func() {
				svdeps.GroupDeps, svdeps.GroupRepo = prevDeps, prevRepo
				svdeps.CreateHook = prevHook
			})
			wired, booted, repoRead := false, false, false
			svdeps.GroupDeps = func(*options.Options) (*sandbox.Deps, error) {
				wired = true
				return scaffoldDeps(t), nil
			}
			svdeps.GroupRepo = func() *sandbox.Repo {
				repoRead = true
				return sandbox.NewRepo()
			}
			svdeps.CreateHook = func(_ *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
				booted = true
				return nil, errors.New("the use case ran")
			}

			args := []string{"sandbox-dev", verb, "-backend=real"}
			switch verb {
			case "exec":
				args = append(args, "sb-1", "--", "/bin/true")
			case "stop":
				args = append(args, "sb-1")
			}
			code, stdout, stderr := runSandbox(t, args...)

			if code != options.ExitUsage {
				t.Fatalf("sandbox %s -backend=real exited %d, want %d (stdout %q stderr %q)",
					verb, code, options.ExitUsage, stdout, stderr)
			}
			if wired {
				t.Error("the real backend refusal came after a backend was wired: a real " +
					"VM can be booted on a host whose assets are present, which is the leak " +
					"this refusal exists to prevent")
			}
			if booted {
				t.Error("the create use case ran: a VM was booted and would outlive the process")
			}
			if repoRead {
				t.Error("the in-process repo was resolved for a refused verb")
			}
			if stdout != "" {
				t.Errorf("a refused real backend printed to stdout: %q", stdout)
			}
			for _, part := range []string{
				"-backend=" + options.BackendFake,
				"aiboxd create",
			} {
				if !strings.Contains(stderr, part) {
					t.Errorf("the refusal does not mention %q: %q", part, stderr)
				}
			}
			// The TEXT is the refusal's, asserted directly above so it cannot
			// drift; stderr is the standard usage shape (exit 2 prints it).
			if !strings.Contains(stderr, want.Error()) {
				t.Errorf("stderr does not carry the refusal verbatim:\n got %q\nwant %q",
					stderr, want.Error())
			}
		})
	}
}

// TestSandboxRealBackendRefusalCoversEveryMachineVerb derives the classification
// from the TABLE rather than a remembered list: a verb added later that boots or
// execs a guest must be classified explicitly, and the default for a verb this
// code has never seen is REFUSE.
//
// MUTATION: default to false (classify an unknown verb as read-only) -> red on
// the unclassified-verb case, because a verb nobody classified could then leak a
// VMM; drop "exec" from the refused set -> red, because exec still wires a real
// backend.
func TestSandboxRealBackendRefusalCoversEveryMachineVerb(t *testing.T) {
	refused := map[string]bool{"create": true, "exec": true, "stop": true}
	for _, verb := range root.VerbNames() {
		want := refused[verb]
		if got := svdeps.NeedsRealBackend(verb); got != want {
			t.Errorf("svdeps.NeedsRealBackend(%q) = %v, want %v", verb, got, want)
		}
	}
	if !svdeps.NeedsRealBackend("a-verb-that-was-never-classified") {
		t.Error("an unclassified verb is treated as read-only; the safe default is to refuse")
	}
}

// --- the group does not depend on the host's resolver ---------------------

// TestSandboxVerbsNeedNoHostResolver pins that a verb which needs no nameserver
// runs on a host whose resolv.conf names nothing usable. `list` and `get` resolve
// no configuration at all: they read the repository. Resolving the backend for
// them made them refuse on a systemd-resolved host for a host fact they do not
// use.
//
// MUTATION: resolve the backend (svdeps.Open) for `list` or `get` -> red,
// because the stub refusal below is what the invocation reports.
func TestSandboxVerbsNeedNoHostResolver(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)

	// The resolver derivation is a parameter precisely so a test states its host;
	// this is the systemd-resolved host, which has no usable nameserver.
	prev := svdeps.ResolvConfPath
	svdeps.ResolvConfPath = func() string { return testhelp.ConfigFile(t, "nameserver 127.0.0.53\n") }
	t.Cleanup(func() { svdeps.ResolvConfPath = prev })
	prevFallback := svdeps.ResolvFallbackPath
	t.Cleanup(func() { svdeps.ResolvFallbackPath = prevFallback })
	svdeps.ResolvFallbackPath = func() string { return filepath.Join(t.TempDir(), "resolv.conf") }

	for _, argv := range [][]string{
		{"sandbox-dev", "list"},
		{"sandbox-dev", "list", "-json"},
		{"sandbox-dev", "get", sb.ID()},
	} {
		code, _, stderr := runSandbox(t, argv...)
		if code != options.ExitOK {
			t.Errorf("`aiboxd %s` exited %d on a host whose resolv.conf is the stub: %q",
				strings.Join(argv, " "), code, stderr)
		}
	}
}
