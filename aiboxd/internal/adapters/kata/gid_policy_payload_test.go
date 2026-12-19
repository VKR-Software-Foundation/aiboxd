package kata

import (
	"testing"

	"aiboxd/internal/domain"
)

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
// containerSpec(domain.ImageConfig{}, specRequest{}) (payloads.go:348).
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
		policy     domain.UserGroupPolicy
		wantUID    uint32
		wantGID    uint32
		wantGIDWhy string
	}{
		{
			name:       "from-uid takes the gid from the uid",
			policy:     domain.GIDFromUID,
			wantUID:    1000,
			wantGID:    1000,
			wantGIDWhy: "GIDFromUID means the process joins the group of the same number",
		},
		{
			name:       "root leaves the gid at 0",
			policy:     domain.GIDRoot,
			wantUID:    1000,
			wantGID:    0,
			wantGIDWhy: "GIDRoot is the documented default and the Docker behaviour",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := provisionWithImageConfig(t, domain.ImageConfig{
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
