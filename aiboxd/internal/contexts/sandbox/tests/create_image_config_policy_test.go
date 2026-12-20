package tests

import (
	"context"
	"testing"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// TestImageConfigReachesTheContainerSpec is the use case's hop of the -gid-policy
// chain, under the name the requirement uses.
//
// The policy is parsed once at startup (main.resolveGIDPolicy) and has to reach
// the builder that resolves the container's gid. It travels on
// sandbox.GuestSpec.GIDPolicy ALONGSIDE sandbox.GuestSpec.ImageConfig, so the create use case is
// the only place either can be dropped: an adapter that received the config but
// not the policy resolves the gid from the zero value (GIDRoot), and a
// -gid-policy=from-uid run would produce root-group containers while reporting
// nothing wrong.
//
// The missing hop this guards was real: -gid-policy was parsed, validated and
// then passed nowhere, and even after ImageConfig reached the sandbox.GuestSpec the
// policy still did not.
//
// What it proves: the use case hands the policy and the config over together, and
// that pair resolves to the ids the guest will run as. What it does NOT prove:
// that an adapter sent them — kata's
// TestProvisionBuildsTheContainerSpecFromTheImageConfig asserts the wire payload,
// because that is the only place a zero-config payload is visible.
func TestImageConfigReachesTheContainerSpec(t *testing.T) {
	ref, err := image.ParseImageRef("registry.test/team/app:1")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}

	store := &imageConfigStore{cfg: image.ImageConfig{User: "1000", Entrypoint: []string{"/bin/app"}}}

	h := newSupport()
	deps := h.deps()
	deps.Artifacts = store
	agent := &recordingAgent{}
	deps.GuestAgent = agent

	cmd := validCreateCommand()
	cmd.Image = ref.String()
	cmd.ID = "sb-policy"
	cmd.GIDPolicy = kernel.GIDFromUID
	if _, err := sandbox.NewCreateSandbox(deps).CreateSandbox(context.Background(), cmd); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}

	if len(agent.specs) != 1 {
		t.Fatalf("Provision was called %d times, want exactly 1", len(agent.specs))
	}
	got := agent.specs[0]
	if got.GIDPolicy != kernel.GIDFromUID {
		t.Fatalf("sandbox.GuestSpec.GIDPolicy = %v, want %v from sandbox.CreateCommand.GIDPolicy; a dropped "+
			"policy leaves the builder on its zero value (GIDRoot) and -gid-policy=from-uid "+
			"silently produces root-group containers", got.GIDPolicy, kernel.GIDFromUID)
	}

	// The policy is only useful against the uid-only form, so resolve it the way
	// the builder will and assert the value the guest will actually receive.
	uid, gid, err := got.ImageConfig.UserIDs(got.GIDPolicy)
	if err != nil {
		t.Fatalf("UserIDs: %v", err)
	}
	if uid != 1000 || gid != 1000 {
		t.Errorf("process ids from the handed-over spec = %d:%d, want 1000:1000", uid, gid)
	}
}
