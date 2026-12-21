package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// TestSandboxCreateCallsTheUseCaseWithTheParsedCommand is the whole of `create`:
// the flags it parsed are the CreateCommand the use case receives.
//
// The hook records the command the verb submitted and refuses, so nothing boots:
// the claim is the call site, which is the only thing this adapter owns.
//
// MUTATION: drop `-image` from the CreateCommand inside the create verb -> red
// on image. Drop -vcpus (or -memory) -> red on that field. Pass a literal
// instead of the parsed value -> red for any non-default value.
func TestSandboxCreateCallsTheUseCaseWithTheParsedCommand(t *testing.T) {
	var got []sandbox.CreateCommand
	restore := svdeps.CreateHook
	svdeps.CreateHook = func(_ *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
		got = append(got, cmd)
		return nil, errors.New("the hook does not boot")
	}
	defer func() { svdeps.CreateHook = restore }()

	code, _, stderr := runSandbox(t, "sandbox-dev", "create",
		"-image=alpine:3.21", "-memory=384", "-vcpus=3", "-dns=192.0.2.53")
	if code != options.ExitFail {
		t.Fatalf("create exited %d, want %d (the hook's error) — it did not reach the use "+
			"case at all: %q", code, options.ExitFail, stderr)
	}
	if len(got) != 1 {
		t.Fatalf("the use case was called %d time(s), want 1", len(got))
	}
	if got[0].Image != "alpine:3.21" {
		t.Errorf("CreateCommand.Image = %q, want %q; -image did not reach the use case",
			got[0].Image, "alpine:3.21")
	}
	if got[0].MemoryMiB != 384 {
		t.Errorf("CreateCommand.MemoryMiB = %d, want 384; -memory did not reach the use case",
			got[0].MemoryMiB)
	}
	if got[0].VCPUs != 3 {
		t.Errorf("CreateCommand.VCPUs = %d, want 3; -vcpus did not reach the use case",
			got[0].VCPUs)
	}
	// DNS has no default, and the use case refuses to create without a resolver
	// (ErrNoResolver), so an empty list here would make every create fail.
	if len(got[0].DNS) == 0 {
		t.Error("CreateCommand.DNS is empty; the resolved resolvers did not reach the use case")
	}
	if got[0].GIDPolicy != kernel.DefaultUserGroupPolicy {
		t.Errorf("CreateCommand.GIDPolicy = %v, want the resolved default %v",
			got[0].GIDPolicy, kernel.DefaultUserGroupPolicy)
	}
}

// TestSandboxCreateStoresTheSandbox is the second half of create: the aggregate
// the use case returns is STORED, because every other verb reaches it through
// the repo. A create whose result is printed and dropped would make `list` empty
// after a successful create.
//
// MUTATION: drop `repo.Put(sb)` -> red, because the repo stays empty.
func TestSandboxCreateStoresTheSandbox(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	var stored *sandbox.Sandbox
	restore := svdeps.CreateHook
	svdeps.CreateHook = func(d *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
		if len(cmd.DNS) == 0 {
			t.Logf("DEBUG create command has NO DNS; cmd=%+v opts.DNSList()=%v", cmd, cmd.DNS)
		}
		sb, err := sandbox.NewCreateSandbox(*d).CreateSandbox(t.Context(), cmd)
		if err != nil {
			return nil, err
		}
		stored = sb
		return sb, nil
	}
	defer func() { svdeps.CreateHook = restore }()

	code, stdout, stderr := runSandbox(t, "sandbox-dev", "create",
		"-image=alpine:3.20", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("create exited %d (stdout %q stderr %q)", code, stdout, stderr)
	}
	if stored == nil {
		t.Fatal("create did not build a sandbox at all")
	}
	// The repo the verb was handed is the one that must hold the aggregate: a
	// create that prints and drops it makes `list` empty afterwards.
	if ids := repo.IDs(); len(ids) != 1 || ids[0] != stored.ID() {
		t.Errorf("the repo holds %v after create, want [%s]: create did not store the "+
			"aggregate", ids, stored.ID())
	}
	if !strings.Contains(stdout, stored.ID()) {
		t.Errorf("create printed no line naming %q: %q", stored.ID(), stdout)
	}
	_ = deps
}

// --- S5: stdout carries data, stderr carries confirmation -----------------

// TestSandboxCreatePrintsTheIDAloneOnStdout is the stdout-is-data rule at create:
// stdout is "sb-1\n" and nothing else, and the human sentence goes to stderr.
//
// MUTATION: print the old human row to stdout -> red, because stdout is no longer
// exactly the id. Print the human line to nowhere -> red on the empty stderr.
func TestSandboxCreatePrintsTheIDAloneOnStdout(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	restore := svdeps.CreateHook
	svdeps.CreateHook = func(d *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
		return sandbox.NewCreateSandbox(*d).CreateSandbox(t.Context(), cmd)
	}
	defer func() { svdeps.CreateHook = restore }()

	code, out, stderr := runSandbox(t, "sandbox-dev", "create", "-image=alpine:3.20", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("create exited %d (stdout %q stderr %q)", code, out, stderr)
	}
	ids := repo.IDs()
	if len(ids) != 1 {
		t.Fatalf("create stored %d sandbox(es), want 1", len(ids))
	}
	if out != ids[0]+"\n" {
		t.Errorf("create's stdout is %q, want exactly the id %q", out, ids[0]+"\n")
	}
	if strings.TrimSpace(stderr) == "" {
		t.Error("create said nothing on stderr; the human confirmation belongs there")
	}
	if !strings.Contains(stderr, "alpine:3.20") {
		t.Errorf("create's stderr does not name the image it launched: %q", stderr)
	}
	_ = deps
}

// --- create's numeric flags ------------------------------------------------

// TestSandboxCreateRejectsNonPositiveResources is M6: a value the operator typed
// is either honoured or refused, never silently replaced. `create -memory=0`
// used to create a 256 MiB sandbox and exit 0, and `-vcpus=999` simply reached
// the domain's limit; the first is the defect, because the operator asked for
// memory the binary did not give them.
//
// MUTATION: map 0 to the floor again (the previous behaviour) -> red on the
// -memory=0 case. Accept -vcpus=0 -> red on that case. Reject the flags before
// the use case runs and exit 1 instead of 2 -> red on the exit code, which is a
// command line the binary refused.
func TestSandboxCreateRejectsNonPositiveResources(t *testing.T) {
	for _, flag := range []string{"-memory=0", "-memory=-1", "-vcpus=0", "-vcpus=-2"} {
		t.Run(flag, func(t *testing.T) {
			code, stdout, stderr := runSandbox(t, "sandbox-dev", "create",
				"-dns=192.0.2.53", flag)
			if code != options.ExitUsage {
				t.Fatalf("`sandbox create %s` exited %d, want %d (usage): out=%q err=%q",
					flag, code, options.ExitUsage, stdout, stderr)
			}
			if !strings.Contains(stderr, strings.TrimPrefix(flag, "-")) &&
				!strings.Contains(stderr, strings.SplitN(flag, "=", 2)[0]) {
				t.Errorf("the refusal does not name the flag %q: %q", flag, stderr)
			}
			if stdout != "" {
				t.Errorf("a refused create printed to stdout: %q", stdout)
			}
		})
	}
}
