package app

import (
	"context"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// TestExecCommandsCarryTheImagesResolvedUser is the exec half of the C1 fix.
//
// execProcess used to hardcode Process.User{UID:0, GID:0} (kata/payloads.go:600),
// so EVERY fs/* and POST .../command command ran as root no matter what USER the
// image declared and no matter what -gid-policy the operator chose.
//
// The ids are asserted where the APP hands the command to the agent: this package
// is the only hop that knows the sandbox, and it resolves them with the SAME
// domain call the container spec makes (domain.ImageConfig.UserIDs) and the same
// policy, so the container's init process and its exec'd commands cannot disagree.
// The next hop — that the ids reach ExecProcessRequest.Process.User on the wire —
// is asserted by kata's TestExecProcessCarriesTheResolvedUser; neither test
// subsumes the other, and either mutation is caught by exactly one of them.
//
// THE MUTATION IT CATCHES: delete the resolution in app/exec.go or
// app/run_command.go (leave Command.UID/GID zero), or drop
// ports.Command.ImageConfig/GIDPolicy again. Each row below then sees 0:0 and
// reddens — except the "no USER" row, which is 0:0 by the image's own contract
// and is kept precisely so a reader can tell "resolved" from "hardcoded".
func TestExecCommandsCarryTheImagesResolvedUser(t *testing.T) {
	cases := []struct {
		name    string
		user    string
		policy  domain.UserGroupPolicy
		wantUID uint32
		wantGID uint32
	}{
		{name: "uid only, default policy puts the process in the root group", user: "1000", policy: domain.GIDRoot, wantUID: 1000, wantGID: 0},
		{name: "uid only, from-uid policy reuses the uid as the gid", user: "1000", policy: domain.GIDFromUID, wantUID: 1000, wantGID: 1000},
		{name: "uid:gid is taken verbatim", user: "1000:4242", policy: domain.GIDRoot, wantUID: 1000, wantGID: 4242},
		{name: "no USER is uid 0, which is what the image asked for", user: "", policy: domain.GIDFromUID, wantUID: 0, wantGID: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness()
			h.artifacts = nil
			deps := h.deps()
			deps.Artifacts = &imageConfigStore{cfg: domain.ImageConfig{User: tc.user, Cmd: []string{"/bin/app"}}}
			agent := &recordingCommands{}
			deps.Agent = agent
			stream := &recordingStream{}
			deps.Stream = stream
			h.uc = NewCreateSandbox(deps)

			cmd := validCreateCommand()
			cmd.Image = "registry.test/team/app:1"
			cmd.ID = "sb-user"
			cmd.GIDPolicy = tc.policy
			sb, err := h.uc.CreateSandbox(context.Background(), cmd)
			if err != nil {
				t.Fatalf("CreateSandbox: %v", err)
			}

			// Both exec paths must agree: a user honoured on fs/* and dropped on
			// POST .../command is the same defect on half the routes.
			if _, err := NewExecProcess(deps, repoWith(sb)).ExecProcess(
				context.Background(), sb.ID(), ports.Command{Path: "/bin/id"}); err != nil {
				t.Fatalf("ExecProcess: %v", err)
			}
			if _, err := NewRunCommand(deps, repoWith(sb)).RunCommand(
				context.Background(), sb.ID(), ports.Command{Path: "/bin/id"}); err != nil {
				t.Fatalf("RunCommand: %v", err)
			}

			if len(agent.commands) != 1 || len(stream.commands) != 1 {
				t.Fatalf("recorded %d Exec and %d Start commands, want 1 and 1",
					len(agent.commands), len(stream.commands))
			}
			for _, c := range append(append([]ports.Command(nil), agent.commands...), stream.commands...) {
				if c.UID != tc.wantUID || c.GID != tc.wantGID {
					t.Errorf("command %s runs as %d:%d, want %d:%d (image USER %q, policy %v)",
						c.Path, c.UID, c.GID, tc.wantUID, tc.wantGID, tc.user, tc.policy)
				}
			}
		})
	}
}

// recordingCommands is a ports.Agent that records the Command Exec is handed.
type recordingCommands struct {
	commands []ports.Command
}

func (*recordingCommands) WaitReady(context.Context, ports.Machine) error { return nil }

func (*recordingCommands) Provision(context.Context, ports.Machine, ports.GuestSpec) error {
	return nil
}

func (*recordingCommands) Resume(context.Context, ports.Machine, ports.GuestSpec) error {
	return nil
}

func (*recordingCommands) Sync(context.Context, ports.Machine) error { return nil }

func (a *recordingCommands) Exec(_ context.Context, _ ports.Machine, cmd ports.Command) (ports.ExecResult, error) {
	a.commands = append(a.commands, cmd)
	return ports.ExecResult{}, nil
}

// recordingStream records the Command Start is handed. The nil stream and nil
// error are deliberate: these tests assert what the app HANDS OVER, not what a
// consumer does with the stream.
type recordingStream struct {
	commands []ports.Command
}

func (s *recordingStream) Start(_ context.Context, _ ports.Machine, cmd ports.Command) (ports.ExecStream, error) {
	s.commands = append(s.commands, cmd)
	return nil, nil
}
