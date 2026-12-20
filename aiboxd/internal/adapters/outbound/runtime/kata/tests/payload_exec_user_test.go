package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/domain/command"
	"testing"
)

// TestExecProcessUserGroupsAreNotInvented pins the SCOPE of the exec-user fix:
// the exec process carries the uid/gid the image asked for, and NO additional
// groups. Supplementary groups would be a second, unreviewed privilege decision —
// the image config's group list is not parsed anywhere in this implementation —
// so a silent default there would be a grant nobody chose.
//
// THE MUTATION IT CATCHES: populate User.AdditionalGids (for example with the
// container's own list) when building the exec process.
//
// It asserts the builder's return value rather than a request on the wire, so it
// lives beside execProcess; the two tests that assert the WIRE stay in ../guest,
// where they drive the adapter.
func TestExecProcessUserGroupsAreNotInvented(t *testing.T) {
	cmd := command.Command{Path: "/bin/id", UID: 1000, GID: 4242}
	req := payload.ExecProcess("sb-1", "ctr-1", "exec-1", cmd)
	if req.GetProcess() == nil {
		t.Fatal("ExecProcess built no Process")
	}
	if req.GetProcess().GetUser() == nil {
		t.Fatal("execProcess built no User")
	}
	if got := req.GetProcess().GetUser().GetAdditionalGids(); len(got) != 0 {
		t.Errorf("AdditionalGids = %v, want none: this change carries the image's uid/gid only", got)
	}
}
