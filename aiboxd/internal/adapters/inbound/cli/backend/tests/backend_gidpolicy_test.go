package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"

	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// resolveGIDPolicyWithArgs resolves -gid-policy the way main does, from argv and
// then the environment.
//
// Parsing is load-bearing: "was -gid-policy SET?" is decided by the registered
// flag's SET state, and a value read from a bare string would skip the "explicit
// flag vs AIBOXD_GID_POLICY vs default" decision — which is most of what the
// flag means. It goes through options.ResolveConfig, the single resolver the binary uses,
// so a test cannot be green on a precedence chain the binary does not have.
func resolveGIDPolicyWithArgs(t *testing.T, args ...string) kernel.UserGroupPolicy {
	t.Helper()
	if len(args) != 1 {
		t.Fatalf("resolveGIDPolicyWithArgs wants exactly one -gid-policy argument, got %v", args)
	}
	t.Setenv(options.GIDPolicyEnvName(), "")
	o, _, err := options.ResolveConfig(nil, args, testhelp.EnvLookup(nil))
	if err != nil {
		t.Fatalf("options.ResolveConfig(%v): %v", args, err)
	}
	policy, err := o.ResolveGIDPolicy()
	if err != nil {
		t.Fatalf("resolveGIDPolicy: %v", err)
	}
	return policy
}

// recordingCreate drives a real sandbox.CreateSandbox over the fake port set and
// returns the agent that observed it. The GuestSpec the app hands the agent is
// the observation point for the run() tests below: nothing is asserted against
// a hand-written command that could disagree with the one production builds.
func recordingCreate(t *testing.T) (*sandbox.CreateSandbox, *fake.Agent) {
	t.Helper()
	agent := fake.NewAgent(fake.NewRecorder())
	create := sandbox.NewCreateSandbox(backend.BuildDeps(backend.Adapters{
		Runtime:   fake.NewRuntime(fake.NewRecorder()),
		Network:   fake.NewNetwork(fake.NewRecorder()),
		Store:     fake.NewArtifactStore(fake.NewRecorder()),
		Agent:     agent,
		Snapshots: fake.NewSnapshotStore(fake.NewRecorder()),
	}, options.BackendFake, sandbox.NewRepo(), 0, sandbox.NewMachines(), sandbox.NewLocks()))
	return create, agent
}

// oneSpec returns the policy on the single GuestSpec the agent was provisioned
// with, failing when the count is anything else.
func oneSpec(t *testing.T, agent *fake.Agent) kernel.UserGroupPolicy {
	t.Helper()
	specs := agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("Provision was called %d times, want 1", len(specs))
	}
	return specs[0].GIDPolicy
}

// TestGIDPolicyReachesTheCreateCommand is the hop ABOVE the app: the parsed
// -gid-policy value has to be ON the sandbox.CreateCommand that run() submits.
//
// This is where the setting was inert. The parsed policy reached exactly one
// consumer — options.ArtifactsConfig, the working directory's owner — and then stopped:
// run() built sandbox.CreateCommand{Image, MemoryMiB, VCPUs} with no GIDPolicy, so
// every sandbox created by the binary got the zero value (GIDRoot) whatever the
// operator passed. The app hop and the adapter hop were correct the whole time,
// which is exactly why the setting could be reported "closed" twice while
// producing gid 0: each hop was right and the seam between them carried nothing.
func TestGIDPolicyReachesTheCreateCommand(t *testing.T) {
	policy := resolveGIDPolicyWithArgs(t, "-gid-policy=from-uid")
	if policy != kernel.GIDFromUID {
		t.Fatalf("resolveGIDPolicy(-gid-policy=from-uid) = %v, want %v", policy, kernel.GIDFromUID)
	}

	create, agent := recordingCreate(t)
	// A resolver is required by the use case now; this test is about the gid
	// policy, so a documentation address is enough.
	if _, err := create.CreateSandbox(context.Background(),
		backend.CreateCommand("alpine:3.20", 0, 1, policy, []string{"203.0.113.9"})); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}

	if got := oneSpec(t, agent); got != kernel.GIDFromUID {
		t.Fatalf("the guest spec from a -gid-policy=from-uid run carries %v, want %v. The flag "+
			"reached the artifact store and nothing else, so the container's process gid fell "+
			"back to its zero value and from-uid was inert", got, kernel.GIDFromUID)
	}
}

// TestRunPassesThePolicyToItsCreate is the assertion on RUN's own call site.
//
// The test above proves createCommand carries a policy; it would pass unchanged
// if run() went back to an inline sandbox.CreateCommand literal, which is the state
// the defect was in. run() cannot be called here — it serves until a signal or
// runs a demo that needs a boot — so its one create is extracted into
// runCreateCommand and this asserts THAT, through a real CreateSandbox.
func TestRunPassesThePolicyToItsCreate(t *testing.T) {
	policy := resolveGIDPolicyWithArgs(t, "-gid-policy=from-uid")

	create, agent := recordingCreate(t)
	if _, err := create.CreateSandbox(context.Background(),
		backend.RunCreateCommand("alpine:3.20", 0, 1, policy, []string{"203.0.113.9"})); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}
	if got := oneSpec(t, agent); got != kernel.GIDFromUID {
		t.Fatalf("run's create carried GIDPolicy %v, want %v; the parsed flag never left the "+
			"startup scope, so -gid-policy was decorative", got, kernel.GIDFromUID)
	}
}

// TestHTTPCreateUsesTheGIDPolicy is the OTHER create path.
//
// `make conformance` and every SDK client create sandboxes through
// POST /v3/sandboxes, not through run()'s demo, so a policy wired only into
// run() would leave the realistic path inert. The server holds the policy
// because a HandlerFunc has no per-request channel for it
// (func(*Server, ResponseWriter, *Request)), so handleCreate reads it there.
//
// It drives the real route over the real use case and asserts on the GuestSpec a
// fake agent received: a handler that ignores the server's field fails here
// instead of passing on a field read-back.
func TestHTTPCreateUsesTheGIDPolicy(t *testing.T) {
	agent := fake.NewAgent(fake.NewRecorder())
	rec := fake.NewRecorder()
	repo := sandbox.NewRepo()
	create := sandbox.NewCreateSandbox(backend.BuildDeps(backend.Adapters{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Store:     fake.NewArtifactStore(rec),
		Agent:     agent,
		Snapshots: fake.NewSnapshotStore(rec),
	}, options.BackendFake, repo, 0, sandbox.NewMachines(), sandbox.NewLocks()))

	images, err := daemon.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	srv := daemon.NewSandboxServer(create, repo, images, daemon.ServerOptions{AuthToken: "gid-policy-test-token"})
	srv.SetGIDPolicy(kernel.GIDFromUID)
	// A resolver is required by the use case, on this path as much as through
	// run(); see TestHTTPCreateUsesTheResolvers for the hop that asserts it.
	srv.SetDNS([]string{"203.0.113.9"})

	body := []byte(`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"gid-http"}`)
	req := httptest.NewRequest(http.MethodPost, "/v3/sandboxes", bytes.NewReader(body))
	req.Header.Set("content-type", "application/json")
	req.Header.Set("Authorization", "Bearer gid-policy-test-token")
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("POST /v3/sandboxes = %d: %s", res.Code, res.Body.String())
	}

	if got := oneSpec(t, agent); got != kernel.GIDFromUID {
		t.Fatalf("the HTTP create path produced GuestSpec.GIDPolicy = %v, want %v. "+
			"handlers/sandbox_create.go builds its own sandbox.CreateCommand, so the flag stays inert for "+
			"every SDK-created sandbox unless the server carries the policy", got, kernel.GIDFromUID)
	}
}

// TestHTTPCreateUsesTheResolvers is the OTHER create path for -dns.
//
// `make conformance` and every SDK client create sandboxes through
// POST /v3/sandboxes, not through run()'s demo, so resolvers wired only into
// run() would leave the realistic path refusing every create (the use case
// requires a resolver) or, worse, serving one with a resolver nobody chose.
// handlers/sandbox_create.go builds its own sandbox.CreateCommand, so the list has to be
// installed on the server and read there.
//
// MUTATION: dropping SetDNS from serveHTTP's install block, or the DNS field
// from the handler's command — the spec then carries no resolver, the create is
// refused, and this reddens on the status code.
func TestHTTPCreateUsesTheResolvers(t *testing.T) {
	agent := fake.NewAgent(fake.NewRecorder())
	rec := fake.NewRecorder()
	repo := sandbox.NewRepo()
	create := sandbox.NewCreateSandbox(backend.BuildDeps(backend.Adapters{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Store:     fake.NewArtifactStore(rec),
		Agent:     agent,
		Snapshots: fake.NewSnapshotStore(rec),
	}, options.BackendFake, repo, 0, sandbox.NewMachines(), sandbox.NewLocks()))

	images, err := daemon.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	srv := daemon.NewSandboxServer(create, repo, images,
		daemon.ServerOptions{AuthToken: "dns-test-token"})
	srv.SetDNS([]string{"203.0.113.9", "198.51.100.7"})

	body := []byte(`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"dns-http"}`)
	req := httptest.NewRequest(http.MethodPost, "/v3/sandboxes", bytes.NewReader(body))
	req.Header.Set("content-type", "application/json")
	req.Header.Set("Authorization", "Bearer dns-test-token")
	res := httptest.NewRecorder()
	srv.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("POST /v3/sandboxes = %d: %s", res.Code, res.Body.String())
	}

	specs := agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("provision specs = %d, want 1", len(specs))
	}
	want := []string{"203.0.113.9", "198.51.100.7"}
	if !reflect.DeepEqual(specs[0].DNS, want) {
		t.Fatalf("GuestSpec.DNS = %v, want the server's %v; an SDK-created sandbox would "+
			"otherwise be refused for having no resolver", specs[0].DNS, want)
	}
}

// TestCreateCommandOmitsNothingButWhatItIsGiven pins the helper's shape: it
// must pass every argument through, so the tests above cannot pass on a helper
// that ignores its policy parameter and hardcodes the default.
func TestCreateCommandOmitsNothingButWhatItIsGiven(t *testing.T) {
	cmd := backend.CreateCommand("registry.test/a:1", 256, 2, kernel.GIDFromUID, []string{"203.0.113.9"})
	if cmd.Image != "registry.test/a:1" || cmd.MemoryMiB != 256 || cmd.VCPUs != 2 {
		t.Fatalf("createCommand dropped a field: %+v", cmd)
	}
	if cmd.GIDPolicy != kernel.GIDFromUID {
		t.Fatalf("createCommand.GIDPolicy = %v, want %v", cmd.GIDPolicy, kernel.GIDFromUID)
	}
	if got := cmd.DNS; len(got) != 1 || got[0] != "203.0.113.9" {
		t.Fatalf("createCommand.DNS = %v, want [203.0.113.9]: the options.ResolveConfig resolvers must ride "+
			"the command, or every sandbox is refused for having none", got)
	}
	// The zero policy must survive as the zero policy, so the helper does not
	// silently substitute the default.
	if got := backend.CreateCommand("alpine:3.20", 0, 1, kernel.GIDRoot, nil); got.GIDPolicy != kernel.GIDRoot {
		t.Fatalf("createCommand(GIDRoot).GIDPolicy = %v, want GIDRoot", got.GIDPolicy)
	}
}
