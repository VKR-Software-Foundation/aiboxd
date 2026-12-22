package payload

import (
	"fmt"
	"strings"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
)

// Seccomp actions and the minimum/maximum errno value OCI accepts.
const (
	SeccompActionKill        = "SCMP_ACT_KILL"
	SeccompActionKillProcess = "SCMP_ACT_KILL_PROCESS"
	SeccompActionKillThread  = "SCMP_ACT_KILL_THREAD"
	SeccompActionTrap        = "SCMP_ACT_TRAP"
	SeccompActionErrno       = "SCMP_ACT_ERRNO"
	SeccompActionTrace       = "SCMP_ACT_TRACE"
	SeccompActionAllow       = "SCMP_ACT_ALLOW"
	SeccompActionLog         = "SCMP_ACT_LOG"
	SeccompActionNotify      = "SCMP_ACT_NOTIFY"

	seccompErrnoPerm = 1
	minSeccompErrno  = 1
	maxSeccompErrno  = 4095
	maxSeccompArg    = 5
)

// SeccompPolicy is the explicit OCI seccomp profile model for a container
// spec. It mirrors the OCI runtime-spec fields without leaking the generated
// protobuf types into the domain-facing payload API.
//
// A nil *SeccompPolicy is the default hardened profile: an allow-by-default
// deny-list that returns EPERM for dangerous syscalls (mount, ptrace, bpf,
// unshare, module loading, keyrings, io_uring and friends). That keeps ordinary
// shell/CLI workloads working while removing the kernel surfaces a sandboxed
// workload never needs.
//
// A non-nil policy is explicit. Its zero value is the strictest profile:
// default action SCMP_ACT_ERRNO with no syscall allow rules, which denies every
// syscall. An explicit escape hatch is a policy whose DefaultAction is
// SCMP_ACT_ALLOW and whose Syscalls list is empty.
type SeccompPolicy struct {
	// DefaultAction is the action applied to syscalls not matched by a rule.
	// Empty in an explicit policy means SCMP_ACT_ERRNO (deny by default).
	DefaultAction string
	// Architectures is the OCI architecture list. Empty uses the default set
	// covering the amd64 and arm64 guest ABIs.
	Architectures []string
	// Flags are the OCI seccomp flags (SECCOMP_FILTER_FLAG_*).
	Flags []string
	// Syscalls are the syscall rules.
	Syscalls []SeccompSyscall
}

// SeccompSyscall is one OCI syscall rule: the names it matches and the action
// applied to them, optionally with an errno return code and argument filters.
type SeccompSyscall struct {
	Names    []string
	Action   string
	ErrnoRet *uint32
	Args     []SeccompArg
}

// SeccompArg is one OCI seccomp argument comparison.
type SeccompArg struct {
	Index    uint64
	Value    uint64
	ValueTwo uint64
	Op       string
}

// DefaultBlockedSyscalls returns a fresh copy of the dangerous syscalls the
// default profile denies with EPERM. The list is deliberately conservative:
// it removes namespace/mount manipulation, kernel module loading, tracing and
// keyring access, swap/reboot/kexec, io_uring and other attack surfaces that a
// normal container workload does not need. It does not block process creation,
// exec, file I/O, sleeps or signal handling, so the pause container and normal
// shell/CLI workloads keep working.
func DefaultBlockedSyscalls() []string {
	return []string{
		"add_key",
		"bpf",
		"delete_module",
		"finit_module",
		"fsconfig",
		"fsmount",
		"fsopen",
		"fspick",
		"init_module",
		"io_uring_enter",
		"io_uring_register",
		"io_uring_setup",
		"kexec_file_load",
		"kexec_load",
		"keyctl",
		"mount",
		"mount_setattr",
		"move_mount",
		"name_to_handle_at",
		"open_by_handle_at",
		"open_tree",
		"perf_event_open",
		"personality",
		"pivot_root",
		"process_vm_readv",
		"process_vm_writev",
		"ptrace",
		"reboot",
		"request_key",
		"setns",
		"swapoff",
		"swapon",
		"umount",
		"umount2",
		"unshare",
		"userfaultfd",
	}
}

// defaultSeccompArchitectures are the architectures the guest images target:
// the x86_64 family (including the compat ABIs the demo config named) plus
// aarch64 for arm64 guests.
func defaultSeccompArchitectures() []string {
	return []string{"SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32", "SCMP_ARCH_AARCH64"}
}

func defaultSeccompPolicy() *SeccompPolicy {
	errno := uint32(seccompErrnoPerm)
	return &SeccompPolicy{
		DefaultAction: SeccompActionAllow,
		Architectures: defaultSeccompArchitectures(),
		Syscalls: []SeccompSyscall{
			{
				Names:    DefaultBlockedSyscalls(),
				Action:   SeccompActionErrno,
				ErrnoRet: &errno,
			},
		},
	}
}

// seccompToOCI resolves a policy (nil = safe default profile) into the OCI
// seccomp message kata-agent applies. Invalid policies are named errors rather
// than silently dropped rules: rustjail skips unknown syscall names with only a
// log, so a typo would otherwise look like a profile that protects nothing.
func seccompToOCI(policy *SeccompPolicy) (*agentgrpc.LinuxSeccomp, error) {
	if policy == nil {
		policy = defaultSeccompPolicy()
	}
	defaultAction := policy.DefaultAction
	if defaultAction == "" {
		defaultAction = SeccompActionErrno
	}
	if !validSeccompAction(defaultAction) {
		return nil, fmt.Errorf("seccomp policy: unknown default action %q", defaultAction)
	}

	architectures := policy.Architectures
	if len(architectures) == 0 {
		architectures = defaultSeccompArchitectures()
	}
	for _, arch := range architectures {
		if !validSeccompArchitecture(arch) {
			return nil, fmt.Errorf("seccomp policy: unknown architecture %q", arch)
		}
	}
	for _, flag := range policy.Flags {
		if !validSeccompFlag(flag) {
			return nil, fmt.Errorf("seccomp policy: unknown flag %q", flag)
		}
	}

	out := &agentgrpc.LinuxSeccomp{
		DefaultAction: defaultAction,
		Architectures: append([]string(nil), architectures...),
		Flags:         append([]string(nil), policy.Flags...),
	}
	for i, rule := range policy.Syscalls {
		converted, err := seccompSyscallToOCI(rule, i)
		if err != nil {
			return nil, err
		}
		out.Syscalls = append(out.Syscalls, converted)
	}
	return out, nil
}

func seccompSyscallToOCI(rule SeccompSyscall, index int) (*agentgrpc.LinuxSyscall, error) {
	if len(rule.Names) == 0 {
		return nil, fmt.Errorf("seccomp policy: syscall rule %d has no names", index)
	}
	if rule.Action == "" {
		return nil, fmt.Errorf("seccomp policy: syscall rule %d has an empty action", index)
	}
	if !validSeccompAction(rule.Action) {
		return nil, fmt.Errorf("seccomp policy: unknown syscall action %q", rule.Action)
	}
	names := make([]string, len(rule.Names))
	for j, name := range rule.Names {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("seccomp policy: syscall rule %d has an empty syscall name", index)
		}
		names[j] = name
	}
	converted := &agentgrpc.LinuxSyscall{Names: names, Action: rule.Action}
	if rule.ErrnoRet != nil {
		if rule.Action != SeccompActionErrno && rule.Action != SeccompActionTrace {
			return nil, fmt.Errorf("seccomp policy: errnoRet is only valid with %s or %s, got action %q",
				SeccompActionErrno, SeccompActionTrace, rule.Action)
		}
		if *rule.ErrnoRet < minSeccompErrno || *rule.ErrnoRet > maxSeccompErrno {
			return nil, fmt.Errorf("seccomp policy: invalid errnoRet %d: expected %d..%d",
				*rule.ErrnoRet, minSeccompErrno, maxSeccompErrno)
		}
		converted.ErrnoRet = &agentgrpc.LinuxSyscall_Errnoret{Errnoret: *rule.ErrnoRet}
	}
	for _, arg := range rule.Args {
		if arg.Index > maxSeccompArg {
			return nil, fmt.Errorf("seccomp policy: arg index %d out of range (0..%d)", arg.Index, maxSeccompArg)
		}
		if !validSeccompOp(arg.Op) {
			return nil, fmt.Errorf("seccomp policy: unknown arg comparison op %q", arg.Op)
		}
		converted.Args = append(converted.Args, &agentgrpc.LinuxSeccompArg{
			Index:    arg.Index,
			Value:    arg.Value,
			ValueTwo: arg.ValueTwo,
			Op:       arg.Op,
		})
	}
	return converted, nil
}

func validSeccompAction(action string) bool {
	switch action {
	case SeccompActionKill, SeccompActionKillProcess, SeccompActionKillThread,
		SeccompActionTrap, SeccompActionErrno, SeccompActionTrace,
		SeccompActionAllow, SeccompActionLog, SeccompActionNotify:
		return true
	}
	return false
}

func validSeccompArchitecture(arch string) bool {
	switch arch {
	case "SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32",
		"SCMP_ARCH_AARCH64", "SCMP_ARCH_ARM", "SCMP_ARCH_PPC64LE",
		"SCMP_ARCH_S390X", "SCMP_ARCH_RISCV64":
		return true
	}
	return false
}

func validSeccompFlag(flag string) bool {
	switch flag {
	case "SECCOMP_FILTER_FLAG_TSYNC", "SECCOMP_FILTER_FLAG_LOG",
		"SECCOMP_FILTER_FLAG_SPEC_ALLOW", "SECCOMP_FILTER_FLAG_NEW_LISTENER",
		"SECCOMP_FILTER_FLAG_WAIT_KILLABLE_RECV":
		return true
	}
	return false
}

func validSeccompOp(op string) bool {
	switch op {
	case "SCMP_CMP_NE", "SCMP_CMP_LT", "SCMP_CMP_LE", "SCMP_CMP_EQ",
		"SCMP_CMP_GE", "SCMP_CMP_GT", "SCMP_CMP_MASKED_EQ":
		return true
	}
	return false
}
