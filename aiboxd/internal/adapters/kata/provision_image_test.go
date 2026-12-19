package kata

import (
	"testing"

	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// realContainerCreate returns the LAST CreateContainerRequest the stub agent
// received. Provision creates the pause container first and the real one second
// (agent_test.go:TestAgentCreatesThePauseContainerFirst), so the last request is
// the container the image describes.
func realContainerCreate(t *testing.T, stub *testAgent) *agentgrpc.CreateContainerRequest {
	t.Helper()
	stub.mu.Lock()
	defer stub.mu.Unlock()
	var last *agentgrpc.CreateContainerRequest
	for _, c := range stub.calls {
		if c.method != "CreateContainer" {
			continue
		}
		req, ok := c.req.(*agentgrpc.CreateContainerRequest)
		if !ok {
			t.Fatalf("CreateContainer received %T", c.req)
		}
		last = req
	}
	if last == nil {
		t.Fatalf("the agent never received CreateContainer; got %v", stub.methodsLocked())
	}
	if last.GetContainerId() == PauseContainerID {
		t.Fatalf("the last CreateContainer was the pause container; the real container was "+
			"never created (calls: %v)", stub.methodsLocked())
	}
	return last
}

// provisionWithImageConfig provisions one machine with an image-declaring
// GuestSpec and returns the real container's request.
func provisionWithImageConfig(t *testing.T, cfg domain.ImageConfig, policy domain.UserGroupPolicy) *agentgrpc.CreateContainerRequest {
	t.Helper()
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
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
// domain.ImageConfig and a zero specRequest. So an image's User never reached
// the spec, the policy had no uid-only form to act on, and -gid-policy was
// parsed, validated and then silently discarded for every real container.
//
// The assertion is on the request the guest agent actually receives: it is the
// only place the loss is visible, because every earlier hop can be correct while
// the payload is built from an empty config.
func TestProvisionBuildsTheContainerSpecFromTheImageConfig(t *testing.T) {
	create := provisionWithImageConfig(t,
		domain.ImageConfig{
			Entrypoint: []string{"/bin/app"},
			User:       "1000",
			WorkingDir: "/app",
		},
		domain.GIDFromUID)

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
			got, want, domain.GIDFromUID)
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
		domain.ImageConfig{Entrypoint: []string{"/bin/true"}, User: "1000"},
		domain.GIDRoot)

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
	create := provisionWithImageConfig(t,
		domain.ImageConfig{Entrypoint: []string{"/bin/app"}},
		domain.DefaultUserGroupPolicy)

	if !create.GetSandboxPidns() {
		t.Error("SandboxPidns = false on the real container; ExecProcess then cannot join the " +
			"pause container's pid namespace and the exec child fails with EINVAL/ENOMEM")
	}
	if got := create.GetContainerId(); got != containerID {
		t.Errorf("ContainerId = %q, want %q", got, containerID)
	}
	if st := create.GetStorages(); len(st) != 1 || st[0].GetSource() != containerDevice {
		t.Errorf("Storages = %v, want the container rootfs at %s", st, containerDevice)
	}
}
