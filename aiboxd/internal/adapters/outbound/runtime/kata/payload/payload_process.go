package payload

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
)

// ExecProcess builds an exec request with the same default capability set as
// container init: an exec process that lacks CAP_NET_RAW cannot run ping
// either. The default set comes from payload_capabilities.go; a caller that
// wants an explicit restrictive or expanded grant uses ExecProcessWithPolicy.
//
// The process's USER is the one the sandbox was created with (command.Command's
// UID/GID, resolved by the app from the image and its -gid-policy), not a
// hardcoded 0:0. Hardcoding it was the defect: the container honoured
// ImageConfig.User while every exec ran as root, so an unprivileged image could
// have its files rewritten and its commands escalated through fs/* and cmd/*.
// The zero value still yields 0:0, which is the image's own answer when no USER
// is declared.
func ExecProcess(containerID, execID string, cmd command.Command) *agentgrpc.ExecProcessRequest {
	env := cmd.Env
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.ExecProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Process:     execProcess(commandArgs(cmd), cmd, defaultCapabilities()),
	}
}

// ExecProcessWithPolicy is ExecProcess with an explicit capability policy. A
// nil policy means the compatibility default; a non-nil policy resolves through
// the same CapabilityPolicy model as containerSpec.
func ExecProcessWithPolicy(containerID, execID string, cmd command.Command, policy *CapabilityPolicy) (*agentgrpc.ExecProcessRequest, error) {
	caps, err := capabilitiesFor(policy)
	if err != nil {
		return nil, err
	}
	return &agentgrpc.ExecProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Process:     execProcess(commandArgs(cmd), cmd, caps),
	}, nil
}

// commandArgs builds argv for ExecProcess: argv[0] is the binary itself, so the
// path must lead rather than be dropped.
func commandArgs(cmd command.Command) []string {
	args := make([]string, 0, len(cmd.Args)+1)
	args = append(args, cmd.Path)
	return append(args, cmd.Args...)
}

// execProcess is the process half of an exec request.
//
// args is passed separately because the argv is built by commandArgs (Path then
// Args) while the identity comes from the command itself; deriving the argv here
// would make the two builders drift.
func execProcess(args []string, cmd command.Command, caps *agentgrpc.LinuxCapabilities) *agentgrpc.Process {
	env := cmd.Env
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.Process{
		Terminal:     false,
		Args:         args,
		Env:          env,
		Cwd:          "/",
		Capabilities: caps,
		Rlimits: []*agentgrpc.POSIXRlimit{
			{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
		},
		// UID and GID only. AdditionalGids is left empty deliberately: the
		// image config's supplementary group list is not parsed anywhere in this
		// pass, so inventing one here would be an unreviewed grant.
		User: &agentgrpc.User{UID: cmd.UID, GID: cmd.GID},
	}
}
