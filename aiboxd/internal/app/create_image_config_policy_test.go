package app

import (
	"context"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// recordingAgent is a ports.Agent that records the GuestSpec it is given. The
// in-memory fake does this too, but only through its concrete type; here the
// point is the app's own behaviour, so a two-line recorder is clearer than
// importing an adapter into a use-case test.
type recordingAgent struct {
	specs []ports.GuestSpec
}

func (a *recordingAgent) WaitReady(context.Context, ports.Machine) error { return nil }

func (a *recordingAgent) Provision(_ context.Context, _ ports.Machine, spec ports.GuestSpec) error {
	a.specs = append(a.specs, spec)
	return nil
}

func (a *recordingAgent) Resume(context.Context, ports.Machine, ports.GuestSpec) error { return nil }

func (a *recordingAgent) Sync(context.Context, ports.Machine) error { return nil }

func (a *recordingAgent) Exec(context.Context, ports.Machine, ports.Command) (ports.ExecResult, error) {
	return ports.ExecResult{}, nil
}

var _ ports.Agent = (*recordingAgent)(nil)

// TestImageConfigReachesTheContainerSpec is the APP hop of the -gid-policy
// chain, under the name the requirement uses.
//
// The policy is parsed once at startup (main.resolveGIDPolicy) and has to reach
// the builder that resolves the container's gid. It travels on
// ports.GuestSpec.GIDPolicy ALONGSIDE ports.GuestSpec.ImageConfig, so the app is
// the only place either can be dropped: an adapter that received the config but
// not the policy resolves the gid from the zero value (GIDRoot), and a
// -gid-policy=from-uid run would produce root-group containers while reporting
// nothing wrong.
//
// The missing hop this guards was real: -gid-policy was parsed, validated and
// then passed nowhere, and even after ImageConfig reached the GuestSpec the
// policy still did not.
//
// What it proves: the app hands the policy and the config over together, and
// that pair resolves to the ids the guest will run as. What it does NOT prove:
// that an adapter sent them — kata's
// TestProvisionBuildsTheContainerSpecFromTheImageConfig asserts the wire
// payload, because that is the only place a zero-config payload is visible.
func TestImageConfigReachesTheContainerSpec(t *testing.T) {
	ref, err := domain.ParseImageRef("registry.test/team/app:1")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}

	store := &imageConfigStore{cfg: domain.ImageConfig{User: "1000", Entrypoint: []string{"/bin/app"}}}

	h := newHarness()
	h.artifacts = nil // unused; the store above is the one under test
	deps := h.deps()
	deps.Artifacts = store
	deps.Agent = &recordingAgent{}
	h.uc = NewCreateSandbox(deps)

	cmd := validCreateCommand()
	cmd.Image = ref.String()
	cmd.ID = "sb-policy"
	cmd.GIDPolicy = domain.GIDFromUID
	if _, err := h.uc.CreateSandbox(context.Background(), cmd); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}

	rec := deps.Agent.(*recordingAgent)
	if len(rec.specs) != 1 {
		t.Fatalf("Provision was called %d times, want exactly 1", len(rec.specs))
	}
	got := rec.specs[0]
	if got.GIDPolicy != domain.GIDFromUID {
		t.Fatalf("GuestSpec.GIDPolicy = %v, want %v from CreateCommand.GIDPolicy; a dropped "+
			"policy leaves the builder on its zero value (GIDRoot) and -gid-policy=from-uid "+
			"silently produces root-group containers", got.GIDPolicy, domain.GIDFromUID)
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
