package payload

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/command"
)

// mobyDefaultCapabilities is copied verbatim from demo/agent-probe/spec.go,
// which took it from Moby's daemon/pkg/oci/caps/defaults.go DefaultCapabilities
// — the set Kata's own runtime receives for an unprivileged container.
//
// CAP_NET_RAW is in the list. It was missing from an earlier demo list, and
// because rustjail's restrict_bounding_set drops every capability the spec does
// not name, the guest could not open SOCK_RAW: ping printed its header and the
// reason went to stderr, which nothing captured. The failure was silent.
func mobyDefaultCapabilities() []string {
	return []string{
		"CAP_CHOWN",
		"CAP_DAC_OVERRIDE",
		"CAP_FSETID",
		"CAP_FOWNER",
		"CAP_MKNOD",
		"CAP_NET_RAW",
		"CAP_SETGID",
		"CAP_SETUID",
		"CAP_SETFCAP",
		"CAP_SETPCAP",
		"CAP_NET_BIND_SERVICE",
		"CAP_SYS_CHROOT",
		"CAP_KILL",
		"CAP_AUDIT_WRITE",
	}
}

// defaultCapabilities applies the same list to all five OCI sets. Kata only
// applies what the spec names, so an omitted set is an absent set.
func defaultCapabilities() *agentgrpc.LinuxCapabilities {
	caps := mobyDefaultCapabilities()
	return &agentgrpc.LinuxCapabilities{
		Bounding:    append([]string(nil), caps...),
		Effective:   append([]string(nil), caps...),
		Inheritable: append([]string(nil), caps...),
		Permitted:   append([]string(nil), caps...),
		Ambient:     append([]string(nil), caps...),
	}
}

// ExecProcess builds an exec request with the same capability set as container
// init: an exec process that lacks CAP_NET_RAW cannot run ping either.
//
// The process's USER is the one the sandbox was created with (command.Command's
// UID/GID, resolved by the app from the image and its -gid-policy), not a
// hardcoded 0:0. Hardcoding it was the defect: the container honoured
// ImageConfig.User while every exec ran as root, so an unprivileged image could
// have its files rewritten and its commands escalated through fs/* and cmd/*.
// The zero value still yields 0:0, which is the image's own answer when no USER
// is declared.
func ExecProcess(sandboxID, containerID, execID string, cmd command.Command) *agentgrpc.ExecProcessRequest {
	env := cmd.Env
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.ExecProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Process:     execProcess(commandArgs(cmd), cmd),
	}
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
func execProcess(args []string, cmd command.Command) *agentgrpc.Process {
	env := cmd.Env
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.Process{
		Terminal:     false,
		Args:         args,
		Env:          env,
		Cwd:          "/",
		Capabilities: defaultCapabilities(),
		Rlimits: []*agentgrpc.POSIXRlimit{
			{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
		},
		// UID and GID only. AdditionalGids is left empty deliberately: the
		// image config's supplementary group list is not parsed anywhere in this
		// pass, so inventing one here would be an unreviewed grant.
		User: &agentgrpc.User{UID: cmd.UID, GID: cmd.GID},
	}
}
