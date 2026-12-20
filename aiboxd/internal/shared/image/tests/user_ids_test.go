package tests

import (
	"testing"

	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// TestUserIDsUIDOnlyFollowsPolicy pins that the uid-only form is a policy, not
// a hardcoded answer. The same image config must produce the gid each policy
// names, so neither reading is baked in.
func TestUserIDsUIDOnlyFollowsPolicy(t *testing.T) {
	tests := []struct {
		policy  kernel.UserGroupPolicy
		wantGID uint32
	}{
		{policy: kernel.GIDFromUID, wantGID: 1000},
		{policy: kernel.GIDRoot, wantGID: 0},
	}

	for _, tt := range tests {
		t.Run(tt.policy.String(), func(t *testing.T) {
			uid, gid, err := image.ImageConfig{User: "1000"}.UserIDs(tt.policy)
			if err != nil {
				t.Fatalf("UserIDs(%v) = %v, want nil", tt.policy, err)
			}
			if uid != 1000 {
				t.Errorf("uid = %d, want 1000; the policy only decides the gid", uid)
			}
			if gid != tt.wantGID {
				t.Errorf("gid = %d, want %d under policy %v", gid, tt.wantGID, tt.policy)
			}
		})
	}
}

// TestUserIDsExplicitGroupIgnoresPolicy pins that a group the image named is
// never overridden: the policy only fills in what the image left out.
func TestUserIDsExplicitGroupIgnoresPolicy(t *testing.T) {
	for _, p := range []kernel.UserGroupPolicy{kernel.GIDFromUID, kernel.GIDRoot} {
		t.Run(p.String(), func(t *testing.T) {
			uid, gid, err := image.ImageConfig{User: "1000:42"}.UserIDs(p)
			if err != nil {
				t.Fatalf("UserIDs(%v) = %v, want nil", p, err)
			}
			if uid != 1000 || gid != 42 {
				t.Fatalf("UserIDs(%v) = %d:%d, want 1000:42; the policy must not override a group the image named", p, uid, gid)
			}
		})
	}
}

// TestUserIDsEmptyUserIsRootUnderBothPolicies pins that no policy reaches the
// empty User: an image with no USER says root, and the uid-only branch is not
// consulted for it.
func TestUserIDsEmptyUserIsRootUnderBothPolicies(t *testing.T) {
	for _, p := range []kernel.UserGroupPolicy{kernel.GIDFromUID, kernel.GIDRoot} {
		t.Run(p.String(), func(t *testing.T) {
			uid, gid, err := image.ImageConfig{User: ""}.UserIDs(p)
			if err != nil {
				t.Fatalf("UserIDs(%v) = %v, want nil", p, err)
			}
			if uid != 0 || gid != 0 {
				t.Fatalf("UserIDs(%v) = %d:%d, want 0:0", p, uid, gid)
			}
		})
	}
}

// TestUserIDsUnknownPolicyIsAnError pins that a policy value outside the two
// known ones is a named error, not a fall-through to whichever branch happens
// to be last. A silent fall-through would apply one policy under the other's
// name, which is exactly the failure a configuration value must not have.
func TestUserIDsUnknownPolicyIsAnError(t *testing.T) {
	const unknown = kernel.UserGroupPolicy(99)

	uid, gid, err := image.ImageConfig{User: "1000"}.UserIDs(unknown)
	if err == nil {
		t.Fatalf("UserIDs(%d) = %d:%d, nil; an unknown policy must be an error, not a fall-through", unknown, uid, gid)
	}
	if !errIs(err, ErrUnknownUserGroupPolicy) {
		t.Fatalf("error %v is not errors.Is(err, ErrUnknownUserGroupPolicy)", err)
	}
}

// TestUserIDsNamedUserNeedsRootfs is the privilege-escape guard: a named User
// is refused rather than guessed, because falling back to uid 0 would run a
// container as root that asked to run as someone else.
func TestUserIDsNamedUserNeedsRootfs(t *testing.T) {
	for _, user := range []string{"nobody", "app:staff", "1000:staff"} {
		t.Run(user, func(t *testing.T) {
			_, _, err := image.ImageConfig{User: user}.UserIDs(kernel.GIDRoot)
			if !errIs(err, ErrUserNameNeedsRootfsResolution) {
				t.Fatalf("UserIDs(User=%q) = %v, want ErrUserNameNeedsRootfsResolution", user, err)
			}
		})
	}
}
