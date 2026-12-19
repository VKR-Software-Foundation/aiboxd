package kata

import (
	"testing"

	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/ports"
)

// TestExecProcessCarriesTheResolvedUser is the WIRE half of the exec-user fix.
//
// execProcess built Process.User{UID:0, GID:0} unconditionally
// (payloads.go:600), so the image's USER and the operator's -gid-policy were
// inert for every exec'd command while the container itself was created with the
// resolved ids (containerSpec, payloads.go:443,466). A container cannot lower
// its privilege by describing itself one way and exec'ing the other, so the two
// must carry the same ids.
//
// The ids arrive on ports.Command (resolved by the app from
// ports.Command.ImageConfig with ports.Command.GIDPolicy) and are asserted on
// the ExecProcessRequest the agent actually receives, through the same in-memory
// ttrpc agent every other agent test uses — not on the struct the builder
// returned, which would not prove the payload was sent.
//
// THE MUTATION IT CATCHES: restore execProcess's `User: &agentgrpc.User{UID: 0,
// GID: 0}`, or drop the Command.UID/GID copy in execProcess. Both edits send
// 0:0 for every row and redden here, even though the app-side test still passes
// (the app would keep handing over the right ids).
func TestExecProcessCarriesTheResolvedUser(t *testing.T) {
	cases := []struct {
		name string
		uid  uint32
		gid  uint32
	}{
		{name: "image USER 1000, root group policy", uid: 1000, gid: 0},
		{name: "image USER 1000:4242", uid: 1000, gid: 4242},
		// The unchanged case, kept so the assertion cannot be satisfied by a
		// hardcoded non-zero value.
		{name: "image with no USER stays root", uid: 0, gid: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stub := newTestAgent()
			udsPath, _ := startAgentMuxer(t, stub)
			a := NewAgent(agentTestGuestPort)
			m := &testMachine{vsockPath: udsPath}

			_, err := a.Exec(withAgentTimeout(t), m, ports.Command{
				Path: "/bin/id",
				UID:  tc.uid,
				GID:  tc.gid,
			})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}

			req, ok := stub.last(t, "ExecProcess").(*agentgrpc.ExecProcessRequest)
			if !ok {
				t.Fatal("agent did not receive an ExecProcessRequest")
			}
			user := req.GetProcess().GetUser()
			if user == nil {
				t.Fatal("ExecProcessRequest.Process carries no User; the guest would run the " +
					"command as the container's init user, not the image's")
			}
			if user.GetUID() != tc.uid || user.GetGID() != tc.gid {
				t.Errorf("exec runs as %d:%d on the wire, want %d:%d",
					user.GetUID(), user.GetGID(), tc.uid, tc.gid)
			}
		})
	}
}

// TestExecStreamCarriesTheResolvedUser is the same assertion for the streaming
// route, which builds its own ExecProcessRequest in stream.go and would
// otherwise be the path a half-wired fix leaves behind.
//
// THE MUTATION IT CATCHES: same edits as above, in the direction that only
// NonStreaming is fixed. Start and Exec share execProcess, so this test is what
// makes "shared" observable.
func TestExecStreamCarriesTheResolvedUser(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
	m := &testMachine{vsockPath: udsPath}

	// The stub answers ExecProcess and then EOF on both readers, so the stream
	// reaches its own state and Start returns a usable handle.
	s, err := a.Start(withAgentTimeout(t), m, ports.Command{Path: "/bin/id", UID: 1000, GID: 4242})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if s == nil {
		t.Fatal("Start returned a nil stream and a nil error")
	}
	defer func() { _ = s.Close() }()

	req, ok := stub.last(t, "ExecProcess").(*agentgrpc.ExecProcessRequest)
	if !ok {
		t.Fatal("agent did not receive an ExecProcessRequest")
	}
	user := req.GetProcess().GetUser()
	if user == nil {
		t.Fatal("the stream's ExecProcessRequest carries no User")
	}
	if user.GetUID() != 1000 || user.GetGID() != 4242 {
		t.Errorf("stream exec runs as %d:%d on the wire, want 1000:4242",
			user.GetUID(), user.GetGID())
	}
}

// TestExecProcessUserGroupsAreNotInvented pins the SCOPE of the exec-user fix:
// the exec process carries the uid/gid the image asked for, and NO additional
// groups. Supplementary groups would be a second, unreviewed privilege decision —
// the image config's group list is not parsed anywhere in this implementation —
// so a silent default there would be a grant nobody chose.
//
// THE MUTATION IT CATCHES: populate User.AdditionalGids (for example with the
// container's own list) when building the exec process.
func TestExecProcessUserGroupsAreNotInvented(t *testing.T) {
	cmd := ports.Command{Path: "/bin/id", UID: 1000, GID: 4242}
	proc := execProcess(commandArgs(cmd), cmd)
	if proc.GetUser() == nil {
		t.Fatal("execProcess built no User")
	}
	if got := proc.GetUser().GetAdditionalGids(); len(got) != 0 {
		t.Errorf("AdditionalGids = %v, want none: this change carries the image's uid/gid only", got)
	}
}
