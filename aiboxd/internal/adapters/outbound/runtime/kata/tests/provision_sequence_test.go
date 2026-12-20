package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/provision"
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
	"context"
	"strconv"
	"testing"
)

// Provisioning sends the proven RPC sequence with the app-supplied sandbox id, the image-configured container spec, and the root GID policy.

// TestProvisionSendsTheProvenSequence pins the full RPC order the demo
// established. Each step is a precondition of the next, so the order IS the
// contract:
//
//	CreateSandbox                            (the agent must know its sandbox)
//	UpdateInterface, UpdateRoutes            (address before default route)
//	CreateContainer(pause), StartContainer   (the namespace must exist)
//	CreateContainer(real), StartContainer    (the real container joins it)
//
// CreateSandboxRequest has no Interfaces/Routes field (agent.pb.go:2015-2037),
// which is why the network is two separate RPCs here and not a
// field on the first one.
func TestProvisionSendsTheProvenSequence(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	want := []string{
		"CreateSandbox",
		"UpdateInterface",
		"UpdateRoutes",
		"CreateContainer",
		"StartContainer",
		"CreateContainer",
		"StartContainer",
	}
	got := stub.methods()
	if len(got) != len(want) {
		t.Fatalf("RPC sequence = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("RPC sequence = %v, want %v", got, want)
		}
	}
}

// TestWaitReadyDoesNotProvision pins the split between waiting and provisioning:
// WaitReady is a liveness gate only. It dials, issues grpc.Health.Check, and
// returns. It must not send any creation RPC, because a second WaitReady that
// re-runs the sequence is the non-idempotency the split exists to remove.
//
// Health is a different ttrpc service from grpc.AgentService, so the stub's
// AgentService call log is empty on success; that emptiness IS the assertion.
func TestWaitReadyDoesNotProvision(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.WaitReady(ctx, m); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	if got := stub.methods(); len(got) != 0 {
		t.Fatalf("WaitReady sent %v, want no AgentService RPC at all: "+
			"the health check is the whole of WaitReady, and provisioning belongs to Provision", got)
	}
	for _, forbidden := range []string{"CreateSandbox", "CreateContainer", "StartContainer", "UpdateInterface", "UpdateRoutes"} {
		if _, ok := stub.payloads[forbidden]; ok {
			t.Fatalf("WaitReady sent %s; it must only check health", forbidden)
		}
	}
}

// TestProvisionUsesTheAppSuppliedSandboxID pins that the guest identity comes
// from the caller, not from the machine. The machine ref is 1 here, so any
// derivation from it (the old strconv.Itoa(int(m.Ref()))) would show up as "1"
// where a real sandbox id was supplied.
func TestProvisionUsesTheAppSuppliedSandboxID(t *testing.T) {
	const (
		sandboxID = "sb-a7f3c2"
		hostname  = "sb-otherend"
	)
	// Two different values on purpose: if Provision collapses them into one
	// field's value, this test still checks each separately below.
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	spec := ports.GuestSpec{SandboxID: sandboxID, Hostname: hostname, Network: testAttachment(),
		ImageConfig: image.ImageConfig{Cmd: []string{"/bin/sh", "-c", "echo container-created"}},
		DNS:         []string{"203.0.113.9"}}
	if err := a.Provision(ctx, m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	req, ok := stub.last(t, "CreateSandbox").(*agentgrpc.CreateSandboxRequest)
	if !ok {
		t.Fatal("agent did not receive a CreateSandboxRequest")
	}
	if got := req.GetSandboxId(); got != sandboxID {
		t.Fatalf("CreateSandboxRequest.SandboxId = %q, want the app-supplied %q "+
			"(machine ref %d must not be the source)", got, sandboxID, m.Ref())
	}
	if got := req.GetHostname(); got != hostname {
		t.Fatalf("CreateSandboxRequest.Hostname = %q, want the app-supplied %q", got, hostname)
	}
	// The old derivation was the decimal machine ref. If it appears in either
	// field, the identity is still machine-derived.
	if ref := strconv.Itoa(int(m.Ref())); req.GetSandboxId() == ref || req.GetHostname() == ref {
		t.Fatalf("sandbox identity is still derived from the machine ref (%q)", ref)
	}
	if req.GetHostname() == "kata-demo" {
		t.Fatal("hostname is the old hardcoded value, not the GuestSpec's")
	}
}

// TestAgentCreateSandboxSendsHostnameAndStorages pins the first RPC of the
// proven sequence: CreateSandbox carries the sandbox id and hostname, and an
// explicitly empty (non-nil) storage list.
func TestAgentCreateSandboxSendsHostnameAndStorages(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	spec := ports.GuestSpec{SandboxID: "sb-1", Hostname: "kata-demo", Network: testAttachment(),
		ImageConfig: image.ImageConfig{Cmd: []string{"/bin/sh", "-c", "echo container-created"}},
		DNS:         []string{"203.0.113.9"}}
	if err := a.Provision(ctx, m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	got, ok := stub.last(t, "CreateSandbox").(*agentgrpc.CreateSandboxRequest)
	if !ok {
		t.Fatal("agent did not receive a CreateSandboxRequest")
	}
	if got.GetHostname() != "kata-demo" {
		t.Errorf("Hostname = %q, want %q", got.GetHostname(), "kata-demo")
	}
	if got.GetSandboxId() != "sb-1" {
		t.Errorf("SandboxId = %q, want %q", got.GetSandboxId(), "sb-1")
	}
	if n := len(got.GetStorages()); n != 0 {
		t.Errorf("Storages has %d entries, want none: the sandbox has no storage of its own", n)
	}
	if n := len(got.GetDns()); n == 0 {
		t.Error("Dns is empty: the guest has no nameserver, so https://<name> fails with " +
			"\"bad address\"; the agent writes this list to the sandbox resolv.conf")
	}
	if got.GetSandboxPidns() {
		t.Error("CreateSandbox sets SandboxPidns; the pause container is what creates the namespace here")
	}
	// The payload is asserted above. The surrounding sequence, including the
	// network RPCs that must follow it, is pinned by
	// TestProvisionSendsTheProvenSequence.
}

// TestAgentCreatesThePauseContainerBeforeTheRealOne pins the ordering the demo
// proved: the pause container registers the shared pid namespace that the real
// container then joins, so creating the real one first fails in the guest with
// EINVAL joining pidns and ENOMEM forking.
func TestAgentCreatesThePauseContainerBeforeTheRealOne(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	// CreateContainer is called twice; the second container's id tells the two
	// apart, so assert on the ids in arrival order rather than on method names.
	stub.mu.Lock()
	var containerIDs []string
	for _, c := range stub.calls {
		if c.method != "CreateContainer" {
			continue
		}
		req, ok := c.req.(*agentgrpc.CreateContainerRequest)
		if !ok {
			stub.mu.Unlock()
			t.Fatalf("CreateContainer received %T", c.req)
		}
		containerIDs = append(containerIDs, req.GetContainerId())
	}
	stub.mu.Unlock()

	if len(containerIDs) != 2 {
		t.Fatalf("CreateContainer called %d times (%v), want twice: pause then real", len(containerIDs), containerIDs)
	}
	if containerIDs[0] != payload.PauseContainerID {
		t.Fatalf("first CreateContainer id = %q, want the pause container %q; "+
			"the real container cannot join a pid namespace that does not exist yet",
			containerIDs[0], payload.PauseContainerID)
	}
	if containerIDs[1] == payload.PauseContainerID {
		t.Fatalf("second CreateContainer id = %q, want the real container", containerIDs[1])
	}

	// StartContainer must also be pause-first, for the same reason: a created
	// but unstarted pause container registers nothing.
	stub.mu.Lock()
	var started []string
	for _, c := range stub.calls {
		if c.method != "StartContainer" {
			continue
		}
		req, ok := c.req.(*agentgrpc.StartContainerRequest)
		if !ok {
			stub.mu.Unlock()
			t.Fatalf("StartContainer received %T", c.req)
		}
		started = append(started, req.GetContainerId())
	}
	stub.mu.Unlock()
	if len(started) != 2 || started[0] != payload.PauseContainerID {
		t.Fatalf("StartContainer order = %v, want the pause container started first", started)
	}
}

// TestAgentRealContainerCarriesSandboxPidns pins the wire fact that made exec
// work: only the real container sets SandboxPidns, because the pause container
// is the one CREATING the namespace.
func TestAgentRealContainerCarriesSandboxPidns(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	ctx := withAgentTimeout(t)
	if err := a.Provision(ctx, m, testGuestSpec()); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	stub.mu.Lock()
	defer stub.mu.Unlock()
	var pause, real *agentgrpc.CreateContainerRequest
	for _, c := range stub.calls {
		if c.method != "CreateContainer" {
			continue
		}
		req := c.req.(*agentgrpc.CreateContainerRequest)
		if req.GetContainerId() == payload.PauseContainerID {
			pause = req
		} else {
			real = req
		}
	}
	if pause == nil || real == nil {
		t.Fatalf("expected both a pause and a real container; got pause=%v real=%v", pause, real)
	}
	if pause.GetSandboxPidns() {
		t.Error("pause container sets SandboxPidns; it is the one creating the namespace")
	}
	if !real.GetSandboxPidns() {
		t.Error("real container does not set SandboxPidns; ExecProcess would fail joining pidns")
	}
}

// provisionWithImageConfig provisions one machine with an image-declaring
// GuestSpec and returns the real container's request.
func provisionWithImageConfig(t *testing.T, cfg image.ImageConfig, policy kernel.UserGroupPolicy) *agentgrpc.CreateContainerRequest {
	t.Helper()
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	spec := ports.GuestSpec{
		SandboxID:   "sb-image",
		Hostname:    "sb-image",
		Network:     testAttachment(),
		ImageConfig: cfg,
		GIDPolicy:   policy,
		// Required by Provision (no resolver is a refused spec); irrelevant to
		// the container assertions and never reached as a resolver here.
		DNS: []string{"203.0.113.9"},
	}
	if err := a.Provision(withAgentTimeout(t), m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return realContainerCreate(t, stub)
}

// TestProvisionBuildsTheContainerSpecFromTheImageConfig is the LAST hop of the
// -gid-policy chain, and the one that was missing.
//
// The first three hops were in place: the artifact carries ImageConfig
// (ports.Artifact.ImageConfig), app.create copies it onto
// ports.GuestSpec.ImageConfig, and containerSpec resolves the process uid/gid
// from it under specRequest.GIDPolicy. But provisionOn called
// CreateContainer(sandboxID, containerID, att, nil), which passes a ZERO
// image.ImageConfig and a zero specRequest. So an image's User never reached
// the spec, the policy had no uid-only form to act on, and -gid-policy was
// parsed, validated and then silently discarded for every real container.
//
// The assertion is on the request the guest agent actually receives: it is the
// only place the loss is visible, because every earlier hop can be correct while
// the payload is built from an empty config.
func TestProvisionBuildsTheContainerSpecFromTheImageConfig(t *testing.T) {
	create := provisionWithImageConfig(t,
		image.ImageConfig{
			Entrypoint: []string{"/bin/app"},
			User:       "1000",
			WorkingDir: "/app",
		},
		kernel.GIDFromUID)

	oci := create.GetOCI()
	if oci.GetProcess() == nil {
		t.Fatal("the real container's CreateContainer carries no Process")
	}

	if got, want := oci.Process.GetUser().GetUID(), uint32(1000); got != want {
		t.Errorf("Process.User.Uid = %d, want %d from the image's User %q", got, want, "1000")
	}
	if got, want := oci.Process.GetUser().GetGID(), uint32(1000); got != want {
		t.Errorf("Process.User.Gid = %d, want %d: the image's User is the uid-only form and "+
			"the GuestSpec policy is %v, so the gid must come from the policy. A gid of 0 "+
			"means the spec was built from a zero ImageConfig/specRequest",
			got, want, kernel.GIDFromUID)
	}
	if got, want := oci.Process.GetCwd(), "/app"; got != want {
		t.Errorf("Process.Cwd = %q, want %q from the image's WorkingDir", got, want)
	}
	if got := oci.Process.GetArgs(); len(got) != 1 || got[0] != "/bin/app" {
		t.Errorf("Process.Args = %v, want the image's Entrypoint [\"/bin/app\"]", got)
	}
}

// TestProvisionAppliesTheRootGIDPolicy is the other direction of the same hop:
// with GIDRoot the uid-only User resolves to gid 0. It exists so the test above
// cannot pass through a builder that always returns the uid for the gid.
func TestProvisionAppliesTheRootGIDPolicy(t *testing.T) {
	create := provisionWithImageConfig(t,
		image.ImageConfig{Entrypoint: []string{"/bin/true"}, User: "1000"},
		kernel.GIDRoot)

	user := create.GetOCI().GetProcess().GetUser()
	if user.GetUID() != 1000 || user.GetGID() != 0 {
		t.Fatalf("Process.User = %d:%d, want 1000:0 under the root gid policy",
			user.GetUID(), user.GetGID())
	}
}

// TestProvisionKeepsTheContainerShape pins the parts CreateContainer already got
// right (the storage and SandboxPidns) so handing the real container an
// image-driven builder cannot quietly change the proven request.
func TestProvisionKeepsTheContainerShape(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	spec := testGuestSpec()
	spec.ImageConfig = image.ImageConfig{Entrypoint: []string{"/bin/app"}}
	spec.GIDPolicy = kernel.DefaultUserGroupPolicy
	deps := provision.Deps{
		Verb: "provision",
		Ref:  m.Ref(),
		Dial: func(ctx context.Context, mm ports.Machine) (*transport.Client, error) {
			return transport.NewVsock(ctx, mm.VsockPath(), agentTestGuestPort)
		},
		ImageContainer: func(sandboxID, cid string, att model.Attachment) (*agentgrpc.CreateContainerRequest, error) {
			return payload.CreateContainerFromImage(sandboxID, cid, att, spec.ImageConfig,
				payload.SpecRequest{GIDPolicy: spec.GIDPolicy})
		},
	}
	if err := provision.Run(withAgentTimeout(t), m, spec, deps); err != nil {
		t.Fatalf("provision.Run: %v", err)
	}
	create := realContainerCreate(t, stub)

	if !create.GetSandboxPidns() {
		t.Error("SandboxPidns = false on the real container; ExecProcess then cannot join the " +
			"pause container's pid namespace and the exec child fails with EINVAL/ENOMEM")
	}
	if got := create.GetContainerId(); got != containerID {
		t.Errorf("ContainerId = %q, want %q", got, containerID)
	}
	if st := create.GetStorages(); len(st) != 1 || st[0].GetSource() != "/dev/vdb" {
		t.Errorf("Storages = %v, want the container rootfs at %s", st, "/dev/vdb")
	}
}

// TestGIDPolicyReachesTheContainerSpec is the requirement's payload assertion:
// an image whose User names only a uid, provisioned under GIDFromUID, must
// reach the guest agent with a process gid equal to that uid; the same input
// under GIDRoot must reach it with gid 0.
//
// The assertion is on the agentgrpc.CreateContainerRequest the adapter SENDS —
// not on ports.GuestSpec, not on an intermediate struct, not on the return of a
// builder called directly. Every hop above the payload can be correct while the
// payload is built from a zero config: that is exactly how -gid-policy was
// reported closed twice while remaining inert, because provisionOn called
// CreateContainer(sandboxID, containerID, att, nil), which hardcodes
// containerSpec(image.ImageConfig{}, SpecRequest{}).
//
// A GuestSpec-level test would pass with that bug in place. This one cannot: it
// reads the request the stub agent received, so a hop that drops the policy or
// the config shows up as gid 0 / uid 0 in the payload.
//
// It differs from TestProvisionBuildsTheContainerSpecFromTheImageConfig in
// scope, not in kind: that test also pins Cwd and Args, this one pins the
// uid/gid PAIR in both policy directions and in one place, under the name the
// requirement uses.
func TestGIDPolicyReachesTheContainerSpec(t *testing.T) {
	// The uid-only form is the only one the policy acts on: with "1000:1000"
	// the gid is already decided and both policies would agree.
	const uidOnly = "1000"

	cases := []struct {
		name       string
		policy     kernel.UserGroupPolicy
		wantUID    uint32
		wantGID    uint32
		wantGIDWhy string
	}{
		{
			name:       "from-uid takes the gid from the uid",
			policy:     kernel.GIDFromUID,
			wantUID:    1000,
			wantGID:    1000,
			wantGIDWhy: "GIDFromUID means the process joins the group of the same number",
		},
		{
			name:       "root leaves the gid at 0",
			policy:     kernel.GIDRoot,
			wantUID:    1000,
			wantGID:    0,
			wantGIDWhy: "GIDRoot is the documented default and the Docker behaviour",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := provisionWithImageConfig(t, image.ImageConfig{
				// The image must be runnable: the builder refuses an image with no
				// command, and that refusal is a different test.
				Entrypoint: []string{"/bin/app"},
				User:       uidOnly,
			}, tc.policy)

			if req.GetOCI() == nil || req.GetOCI().GetProcess() == nil {
				t.Fatalf("the request carries no OCI Process: %v", req.GetOCI())
			}
			user := req.GetOCI().GetProcess().GetUser()
			if user == nil {
				t.Fatalf("OCI Process.User is nil, want %d:%d from User %q under %v; "+
					"a nil user means the image config never reached the builder",
					tc.wantUID, tc.wantGID, uidOnly, tc.policy)
			}

			if user.GetUID() != tc.wantUID {
				t.Errorf("Process.User.Uid = %d, want %d: the uid comes from the image's "+
					"User %q, so a different value means ImageConfig was dropped",
					user.GetUID(), tc.wantUID, uidOnly)
			}
			if user.GetGID() != tc.wantGID {
				t.Errorf("Process.User.Gid = %d, want %d under %v (%s). The image's User "+
					"names only a uid, so the gid can only come from the policy; gid %d here "+
					"means the policy did not reach the spec builder",
					user.GetGID(), tc.wantGID, tc.policy, tc.wantGIDWhy, user.GetGID())
			}
		})
	}
}
