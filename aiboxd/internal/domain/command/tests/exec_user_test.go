package tests

import (
	"context"
	"testing"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// TestExecCommandsCarryTheImagesResolvedUser is the exec half of the C1 fix.
//
// execProcess used to hardcode Process.User{UID:0, GID:0} (kata's
// payload_process.go), so EVERY fs/* and POST .../command command ran as root
// no matter what USER the image declared and no matter what -gid-policy the
// operator chose.
//
// The ids are asserted where the SLICE hands the command to the agent: this
// package is the only hop that knows the sandbox, and it resolves them with the
// SAME image call the container spec makes (image.ImageConfig.UserIDs) and the
// same policy, so the container's init process and its exec'd commands cannot
// disagree. The next hop — that the ids reach ExecProcessRequest.Process.User on
// the wire — is asserted by kata's TestExecProcessCarriesTheResolvedUser; neither
// test subsumes the other, and either mutation is caught by exactly one of them.
//
// THE MUTATION IT CATCHES: delete the resolution in command/usecase/exec.go or
// command/usecase/run_command.go (leave Command.UID/GID zero). Each row below then sees
// 0:0 and reddens — except the "no USER" row, which is 0:0 by the image's own
// contract and is kept precisely so a reader can tell "resolved" from
// "hardcoded".
func TestExecCommandsCarryTheImagesResolvedUser(t *testing.T) {
	cases := []struct {
		name    string
		user    string
		policy  kernel.UserGroupPolicy
		wantUID uint32
		wantGID uint32
	}{
		{name: "uid only, default policy puts the process in the root group", user: "1000", policy: kernel.GIDRoot, wantUID: 1000, wantGID: 0},
		{name: "uid only, from-uid policy reuses the uid as the gid", user: "1000", policy: kernel.GIDFromUID, wantUID: 1000, wantGID: 1000},
		{name: "uid:gid is taken verbatim", user: "1000:4242", policy: kernel.GIDRoot, wantUID: 1000, wantGID: 4242},
		{name: "no USER is uid 0, which is what the image asked for", user: "", policy: kernel.GIDFromUID, wantUID: 0, wantGID: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The create is wired with the recording agent and stream so the
			// sandbox is built from THIS image config and the later exec calls
			// land on the same doubles that recorded the provisioning.
			rec := &recordingCommands{}
			stream := &recordingStream{}
			h := newHarness()
			deps := h.deps()
			deps.Artifacts = &imageConfigStore{cfg: image.ImageConfig{User: tc.user, Cmd: []string{"/bin/app"}}}
			deps.Control = rec
			deps.Stream = stream

			cmd := h.validCreateCommand()
			cmd.Image = "registry.test/team/app:1"
			cmd.ID = "sb-user"
			cmd.GIDPolicy = tc.policy
			sb, err := sandbox.NewCreateSandbox(deps.Deps).CreateSandbox(context.Background(), cmd)
			if err != nil {
				t.Fatalf("CreateSandbox: %v", err)
			}

			// Both exec paths must agree: a user honoured on fs/* and dropped on
			// POST .../command is the same defect on half the routes.
			if _, err := command.NewExecProcess(deps, repoWith(sb)).ExecProcess(
				context.Background(), sb.ID(), command.Command{Path: "/bin/id"}); err != nil {
				t.Fatalf("ExecProcess: %v", err)
			}
			if _, err := command.NewRunCommand(deps, repoWith(sb)).RunCommand(
				context.Background(), sb.ID(), command.Command{Path: "/bin/id"}); err != nil {
				t.Fatalf("RunCommand: %v", err)
			}

			if len(rec.execs) != 1 || len(stream.commands) != 1 {
				t.Fatalf("recorded %d Exec and %d Start commands, want 1 and 1",
					len(rec.execs), len(stream.commands))
			}
			for _, c := range append(append([]command.Command(nil), rec.execs...), stream.commands...) {
				if c.UID != tc.wantUID || c.GID != tc.wantGID {
					t.Errorf("command %s runs as %d:%d, want %d:%d (image USER %q, policy %v)",
						c.Path, c.UID, c.GID, tc.wantUID, tc.wantGID, tc.user, tc.policy)
				}
			}
		})
	}
}

// imageConfigStore is a sandbox.ArtifactStore that reports a declared image
// config, which the in-memory fake cannot: fake.NewArtifactStore echoes paths
// and leaves ImageConfig zero, so a GuestSpec built from it could not tell a
// filled config from a dropped one.
type imageConfigStore struct {
	cfg image.ImageConfig
}

func (s *imageConfigStore) Materialize(_ context.Context, ref image.ImageRef) (sandbox.Artifact, error) {
	return sandbox.Artifact{
		Ref:         ref,
		KernelPath:  "/fake/vmlinux",
		RootFSPath:  "/fake/rootfs.erofs",
		ImagePath:   "/fake/image.ext4",
		ImageConfig: s.cfg,
	}, nil
}

// Writable mirrors the production store's split: Materialize reports no
// writable, this mints the per-sandbox one.
func (s *imageConfigStore) Writable(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	art.WritablePath = "/fake/writables/" + sandboxID + "/artifact.ext4"
	return art, nil
}

func (s *imageConfigStore) Discard(context.Context, string) error { return nil }

func (s *imageConfigStore) Purge(context.Context, string) error { return nil }

func (s *imageConfigStore) Release(context.Context, image.ImageRef) error { return nil }

// The snapshot/resume verbs are not what this double is about: create never
// calls them, and a refusal would be noise.
func (s *imageConfigStore) Preserve(context.Context, string) (int64, error) { return 0, nil }

func (s *imageConfigStore) Reopen(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	art.WritablePath = "/fake/writables/" + sandboxID + "/artifact.ext4"
	return art, nil
}

func (s *imageConfigStore) ClonePreserved(_ context.Context, art sandbox.Artifact, sourceSandboxID, destSandboxID string) (sandbox.Artifact, error) {
	return art, nil
}

func (s *imageConfigStore) DiscardWritable(context.Context, string) error { return nil }

func (s *imageConfigStore) SweepTransient(context.Context, []string, []string) (int, error) {
	return 0, nil
}

var _ sandbox.ArtifactStore = (*imageConfigStore)(nil)

// recordingCommands is a command.GuestAgent that records the Command Exec is
// handed.
type recordingCommands struct {
	execs []command.Command
}

func (*recordingCommands) WaitReady(context.Context, sandbox.Machine) error { return nil }

func (*recordingCommands) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error {
	return nil
}

func (*recordingCommands) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error {
	return nil
}

func (*recordingCommands) Sync(context.Context, sandbox.Machine) error { return nil }

func (a *recordingCommands) Exec(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecResult, error) {
	a.execs = append(a.execs, cmd)
	return command.ExecResult{}, nil
}

// recordingStream records the Command Start is handed. The nil stream and nil
// error are deliberate: these tests assert what the slice HANDS OVER, not what a
// consumer does with the stream.
type recordingStream struct {
	commands []command.Command
}

func (s *recordingStream) Start(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecStream, error) {
	s.commands = append(s.commands, cmd)
	return nil, nil
}

var (
	_ command.GuestAgent   = (*recordingCommands)(nil)
	_ command.ExecStreamer = (*recordingStream)(nil)
	_ command.ExecAgent    = (*recordingCommands)(nil)
)
