package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
	"errors"
	"strings"
	"testing"
)

// The spec's user resolution: uid:gid parsing, uid-only under each GID policy, and a named user refused rather than defaulted to root.

// TestSpecUserNumericUIDGIDIsParsed pins "USER uid:gid". Both numbers reach
// the spec unchanged; no resolution against the rootfs is needed for this form.
func TestSpecUserNumericUIDGIDIsParsed(t *testing.T) {
	tests := []struct {
		name    string
		user    string
		wantUID uint32
		wantGID uint32
	}{
		{name: "uid_and_gid", user: "1000:1001", wantUID: 1000, wantGID: 1001},
		{name: "nobody_group", user: "65534:65534", wantUID: 65534, wantGID: 65534},
		{name: "explicit_root", user: "0:0", wantUID: 0, wantGID: 0},
		{name: "empty_user_is_root", user: "", wantUID: 0, wantGID: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}, User: tt.user}, payload.SpecRequest{})
			if err != nil {
				t.Fatalf("containerSpec(%q) = %v", tt.user, err)
			}
			if spec.Process.User == nil {
				t.Fatal("Process.User is nil")
			}
			if got := spec.Process.User.UID; got != tt.wantUID {
				t.Errorf("User.UID = %d, want %d", got, tt.wantUID)
			}
			if got := spec.Process.User.GID; got != tt.wantGID {
				t.Errorf("User.GID = %d, want %d", got, tt.wantGID)
			}
		})
	}
}

// TestSpecUIDOnlyGIDFollowsTheConfiguredPolicy pins that the uid-only form's
// gid is configuration, not a decision compiled into the builder.
//
// CONVENTION: "USER 1000" carries no group, so the gid comes from
// SpecRequest.GIDPolicy. kernel.GIDRoot puts the process in the root group;
// kernel.GIDFromUID reuses the uid. Both are implemented and neither is argued
// for here: the operator selects one, and DefaultUserGroupPolicy is only the
// compiled-in default. The neighbouring zero-value test covers the unset case.
func TestSpecUIDOnlyGIDFollowsTheConfiguredPolicy(t *testing.T) {
	att := testAttachment()
	cfg := image.ImageConfig{Entrypoint: []string{"/bin/true"}, User: "1000"}

	tests := []struct {
		name    string
		req     payload.SpecRequest
		wantGID uint32
	}{
		{name: "from-uid", req: payload.SpecRequest{GIDPolicy: kernel.GIDFromUID}, wantGID: 1000},
		{name: "root", req: payload.SpecRequest{GIDPolicy: kernel.GIDRoot}, wantGID: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			create, err := payload.CreateContainerFromImage("sb", "c", att, cfg, tt.req)
			if err != nil {
				t.Fatalf("CreateContainerFromImage(%v) = %v", tt.req.GIDPolicy, err)
			}
			if create.OCI == nil || create.OCI.Process == nil || create.OCI.Process.User == nil {
				t.Fatalf("CreateContainerFromImage(%v) built no Process.User", tt.req.GIDPolicy)
			}
			if got := create.OCI.Process.User.UID; got != 1000 {
				t.Errorf("Process.User.UID = %d, want 1000; the policy only decides the gid", got)
			}
			if got := create.OCI.Process.User.GID; got != tt.wantGID {
				t.Errorf("Process.User.GID = %d, want %d under policy %v", got, tt.wantGID, tt.req.GIDPolicy)
			}
		})
	}
}

// TestSpecUIDOnlyZeroValueRequestIsTheDefaultGID pins that an unset policy is
// not a third behaviour.
//
// PauseContainer and CreateContainer construct SpecRequest without GIDPolicy,
// so every one of those reaches the builder as UserGroupPolicy(0). This asserts
// the observable result of that, not the constant: the same uid-only image
// through a zero-value SpecRequest must land in the root group, with the uid
// from the image, exactly as the default policy says.
func TestSpecUIDOnlyZeroValueRequestIsTheDefaultGID(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}, User: "1000"}, payload.SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec with a zero-value SpecRequest = %v", err)
	}
	if spec.Process.User.UID != 1000 {
		t.Errorf("Process.User.UID = %d, want 1000 from the image", spec.Process.User.UID)
	}
	if spec.Process.User.GID != 0 {
		t.Fatalf("Process.User.GID = %d, want 0; an unset policy must be the default (root group), not another behaviour", spec.Process.User.GID)
	}
}

// TestSpecUserNameReturnsANamedErrorNotRoot is the security rule of this
// implementation.
//
// A named user ("USER nobody") needs /etc/passwd from the applied rootfs to
// become a number. This builder has no rootfs view, so it cannot resolve it.
// The defect to prevent is a fallback to 0: a container that says USER nobody
// and runs as root is a privilege escalation that produces no error anywhere.
// The spec must therefore be absent — nil — not a root spec.
func TestSpecUserNameReturnsANamedErrorNotRoot(t *testing.T) {
	for _, user := range []string{"nobody", "nobody:nogroup", "app", "app:staff"} {
		t.Run(user, func(t *testing.T) {
			spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}, User: user}, payload.SpecRequest{})
			if err == nil {
				t.Fatalf("containerSpec(User=%q) = %+v, nil; a named user must not be silently resolved", user, spec)
			}
			if spec != nil {
				t.Fatalf("containerSpec(User=%q) returned a spec alongside its error; a partially built spec is how a root spec reaches the guest: %+v", user, spec.Process.User)
			}
			if !errors.Is(err, image.ErrUserNameNeedsRootfsResolution) {
				t.Fatalf("error %v is not errors.Is(err, image.ErrUserNameNeedsRootfsResolution)", err)
			}
			if !strings.Contains(err.Error(), user) {
				t.Errorf("error %q does not name the user it refused", err)
			}
			if !strings.Contains(err.Error(), "/etc/passwd") {
				t.Errorf("error %q does not say what would be needed to resolve a name", err)
			}
		})
	}
}
