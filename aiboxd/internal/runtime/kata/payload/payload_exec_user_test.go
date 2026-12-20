package payload

import (
	"aiboxd/internal/command"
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
	proc := execProcess(commandArgs(cmd), cmd)
	if proc.GetUser() == nil {
		t.Fatal("execProcess built no User")
	}
	if got := proc.GetUser().GetAdditionalGids(); len(got) != 0 {
		t.Errorf("AdditionalGids = %v, want none: this change carries the image's uid/gid only", got)
	}
}
