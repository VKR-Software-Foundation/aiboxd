package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// TestSandboxCreateCallsTheUseCaseWithTheParsedCommand is the whole of `create`:
// the flags it parsed are the CreateCommand the use case receives.
//
// The seeded fake backend records the aggregate the use case built and the
// GuestSpec it provisioned, so the claim is what reached the use case rather
// than a test seam standing in for it.
//
// MUTATION: drop `-image` from the CreateCommand inside the create verb -> red
// on image. Drop -vcpus (or -memory) -> red on that field. Pass a literal
// instead of the parsed value -> red for any non-default value.
func TestSandboxCreateCallsTheUseCaseWithTheParsedCommand(t *testing.T) {
	deps, repo := seededRepo(t, nil)

	code, stdout, stderr := runSandbox(t, "sandbox-dev", "create",
		"-image=alpine:3.21", "-memory=384", "-vcpus=3", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("create exited %d, want %d (stdout %q stderr %q)",
			code, options.ExitOK, stdout, stderr)
	}
	ids := repo.IDs()
	if len(ids) != 1 {
		t.Fatalf("create stored %d sandbox(es), want 1", len(ids))
	}
	sb, err := repo.Get(ids[0])
	if err != nil {
		t.Fatalf("get stored sandbox %q: %v", ids[0], err)
	}
	if got := sb.Image().String(); got != "alpine:3.21" {
		t.Errorf("sandbox image = %q, want %q; -image did not reach the use case",
			got, "alpine:3.21")
	}
	if got := sb.MemoryMiB(); got != sandbox.MemoryMiB(384) {
		t.Errorf("sandbox memory = %d, want 384; -memory did not reach the use case", got)
	}
	if got := sb.VCPUs(); got != sandbox.VCPUs(3) {
		t.Errorf("sandbox vcpus = %d, want 3; -vcpus did not reach the use case", got)
	}

	agent, ok := deps.GuestAgent.(*fake.Agent)
	if !ok {
		t.Fatalf("seeded deps agent is %T, not *fake.Agent", deps.GuestAgent)
	}
	specs := agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("guest was provisioned %d time(s), want 1", len(specs))
	}
	// DNS has no default, and the use case refuses to create without a resolver
	// (ErrNoResolver), so an empty list here would make every create fail.
	if len(specs[0].DNS) == 0 {
		t.Error("GuestSpec.DNS is empty; the resolved resolvers did not reach the use case")
	}
	foundDNS := false
	for _, server := range specs[0].DNS {
		if server == "192.0.2.53" {
			foundDNS = true
			break
		}
	}
	if !foundDNS {
		t.Errorf("GuestSpec.DNS = %v, want the -dns value 192.0.2.53", specs[0].DNS)
	}
	if specs[0].GIDPolicy != kernel.DefaultUserGroupPolicy {
		t.Errorf("GuestSpec.GIDPolicy = %v, want the resolved default %v",
			specs[0].GIDPolicy, kernel.DefaultUserGroupPolicy)
	}
}

// TestSandboxCreateStoresTheSandbox is the second half of create: the aggregate
// the use case returns is STORED, because every other verb reaches it through
// the repo. A create whose result is printed and dropped would make `list` empty
// after a successful create.
//
// MUTATION: drop `repo.Put(sb)` -> red, because the repo stays empty.
func TestSandboxCreateStoresTheSandbox(t *testing.T) {
	_, repo := seededRepo(t, nil)

	code, stdout, stderr := runSandbox(t, "sandbox-dev", "create",
		"-image=alpine:3.20", "-dns=192.0.2.53")
	if code != options.ExitOK {
		t.Fatalf("create exited %d (stdout %q stderr %q)", code, stdout, stderr)
	}
	ids := repo.IDs()
	if len(ids) != 1 {
		t.Fatalf("the repo holds %v after create, want exactly one sandbox: create did "+
			"not store the aggregate", ids)
	}
	if !strings.Contains(stdout, ids[0]) {
		t.Errorf("create printed no line naming %q: %q", ids[0], stdout)
	}
}

// --- S5: stdout carries data, stderr carries confirmation -----------------

// TestSandboxCreatePrintsTheIDAloneOnStdout is the stdout-is-data rule at create:
// stdout is "sb-1\n" and nothing else, and the human sentence goes to stderr.
//
// MUTATION: print the old human row to stdout -> red, because stdout is no longer
// exactly the id. Print the human line to nowhere -> red on the empty stderr.
func TestSandboxCreatePrintsTheIDAloneOnStdout(t *testing.T) {
	_, repo := seededRepo(t, nil)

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
