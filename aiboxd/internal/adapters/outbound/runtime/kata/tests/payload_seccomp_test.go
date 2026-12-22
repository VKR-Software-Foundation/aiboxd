package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/shared/image"
)

// The guest payload is hardened by default: NoNewPrivileges is on and a
// deny-list seccomp profile blocks dangerous syscalls, while an explicit
// SeccompPolicy replaces it. A nil policy must never mean "no seccomp".

func TestSpecDefaultSeccompAndNoNewPrivilegesAreOn(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/sh"}}, payload.SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if !spec.Process.NoNewPrivileges {
		t.Fatal("Process.NoNewPrivileges = false; the default payload must set no_new_privileges")
	}
	if spec.Linux == nil || spec.Linux.Seccomp == nil {
		t.Fatal("Linux.Seccomp is nil; the default payload must carry a seccomp profile, not no seccomp")
	}
	sc := spec.Linux.Seccomp
	if sc.DefaultAction != payload.SeccompActionAllow {
		t.Fatalf("Seccomp.DefaultAction = %q, want %q (deny-list profile)", sc.DefaultAction, payload.SeccompActionAllow)
	}
	if !contains(sc.Architectures, "SCMP_ARCH_X86_64") {
		t.Errorf("Seccomp.Architectures = %v, want SCMP_ARCH_X86_64", sc.Architectures)
	}
	if !contains(sc.Architectures, "SCMP_ARCH_AARCH64") {
		t.Errorf("Seccomp.Architectures = %v, want SCMP_ARCH_AARCH64", sc.Architectures)
	}
	if len(sc.Syscalls) == 0 {
		t.Fatal("Seccomp.Syscalls is empty; the default profile blocks nothing")
	}

	var blocked []string
	for _, rule := range sc.Syscalls {
		if rule.Action != payload.SeccompActionErrno {
			t.Errorf("default seccomp rule action = %q, want %q", rule.Action, payload.SeccompActionErrno)
			continue
		}
		if got := rule.GetErrnoret(); got != 1 {
			t.Errorf("default seccomp rule errnoRet = %d, want EPERM (1)", got)
		}
		blocked = append(blocked, rule.Names...)
	}
	wantBlocked := []string{
		"ptrace", "bpf", "mount", "umount", "umount2", "unshare", "setns",
		"reboot", "kexec_load", "kexec_file_load", "swapon", "swapoff",
		"init_module", "finit_module", "delete_module", "perf_event_open",
		"userfaultfd", "keyctl", "add_key", "request_key", "open_by_handle_at",
		"process_vm_readv", "process_vm_writev", "personality", "io_uring_setup",
	}
	for _, name := range wantBlocked {
		if !contains(blocked, name) {
			t.Errorf("default seccomp profile does not block %q", name)
		}
	}
	for _, allowed := range []string{"execve", "exit_group", "nanosleep", "clock_nanosleep", "read", "write", "close", "futex"} {
		if contains(blocked, allowed) {
			t.Errorf("default seccomp profile blocks %q; normal workloads and the pause container need it", allowed)
		}
	}
	if got := payload.DefaultBlockedSyscalls(); len(got) == 0 {
		t.Fatal("DefaultBlockedSyscalls() is empty")
	}
}

func TestDefaultSeccompArchitecturesCoverTheGuestABIs(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/sh"}}, payload.SpecRequest{})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	archs := spec.Linux.Seccomp.Architectures
	for _, want := range []string{"SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32", "SCMP_ARCH_AARCH64"} {
		if !contains(archs, want) {
			t.Errorf("default Seccomp.Architectures = %v, missing %s", archs, want)
		}
	}
}

func TestSpecNoNewPrivilegesExplicitOptOut(t *testing.T) {
	falseVal := false
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{NoNewPrivileges: &falseVal})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if spec.Process.NoNewPrivileges {
		t.Fatal("Process.NoNewPrivileges = true with explicit false; the opt-out must be honoured")
	}

	trueVal := true
	spec, err = buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{NoNewPrivileges: &trueVal})
	if err != nil {
		t.Fatalf("containerSpec = %v", err)
	}
	if !spec.Process.NoNewPrivileges {
		t.Fatal("Process.NoNewPrivileges = false with explicit true")
	}
}

func TestSeccompPolicyExplicitConversion(t *testing.T) {
	deny := uint32(13) // EACCES
	policy := &payload.SeccompPolicy{
		DefaultAction: payload.SeccompActionErrno,
		Architectures: []string{"SCMP_ARCH_X86_64"},
		Flags:         []string{"SECCOMP_FILTER_FLAG_LOG"},
		Syscalls: []payload.SeccompSyscall{
			{
				Names:  []string{"read", "write"},
				Action: payload.SeccompActionAllow,
				Args: []payload.SeccompArg{
					{Index: 0, Value: 1, ValueTwo: 2, Op: "SCMP_CMP_EQ"},
				},
			},
			{
				Names:    []string{"ptrace"},
				Action:   payload.SeccompActionErrno,
				ErrnoRet: &deny,
			},
		},
	}
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{Seccomp: policy})
	if err != nil {
		t.Fatalf("containerSpec with explicit policy = %v", err)
	}
	sc := spec.Linux.Seccomp
	if sc.DefaultAction != payload.SeccompActionErrno {
		t.Errorf("DefaultAction = %q, want %q", sc.DefaultAction, payload.SeccompActionErrno)
	}
	if len(sc.Architectures) != 1 || sc.Architectures[0] != "SCMP_ARCH_X86_64" {
		t.Errorf("Architectures = %v, want [SCMP_ARCH_X86_64]", sc.Architectures)
	}
	if len(sc.Flags) != 1 || sc.Flags[0] != "SECCOMP_FILTER_FLAG_LOG" {
		t.Errorf("Flags = %v, want [SECCOMP_FILTER_FLAG_LOG]", sc.Flags)
	}
	if len(sc.Syscalls) != 2 {
		t.Fatalf("Syscalls has %d rules, want 2", len(sc.Syscalls))
	}
	allow := sc.Syscalls[0]
	if allow.Action != payload.SeccompActionAllow {
		t.Errorf("first rule action = %q, want %q", allow.Action, payload.SeccompActionAllow)
	}
	if len(allow.Names) != 2 || allow.Names[0] != "read" || allow.Names[1] != "write" {
		t.Errorf("first rule names = %v, want [read write]", allow.Names)
	}
	if len(allow.Args) != 1 {
		t.Fatalf("first rule args = %v, want one arg", allow.Args)
	}
	arg := allow.Args[0]
	if arg.Index != 0 || arg.Value != 1 || arg.ValueTwo != 2 || arg.Op != "SCMP_CMP_EQ" {
		t.Errorf("converted arg = %+v, want index=0 value=1 valueTwo=2 op=SCMP_CMP_EQ", arg)
	}
	denyRule := sc.Syscalls[1]
	if denyRule.Action != payload.SeccompActionErrno {
		t.Errorf("second rule action = %q, want %q", denyRule.Action, payload.SeccompActionErrno)
	}
	if got := denyRule.GetErrnoret(); got != deny {
		t.Errorf("second rule errnoRet = %d, want %d", got, deny)
	}
}

func TestSeccompPolicyZeroIsStrictestDenyByDefault(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{Seccomp: &payload.SeccompPolicy{}})
	if err != nil {
		t.Fatalf("containerSpec with zero policy = %v", err)
	}
	sc := spec.Linux.Seccomp
	if sc == nil {
		t.Fatal("Seccomp is nil for a non-nil zero policy")
	}
	if sc.DefaultAction != payload.SeccompActionErrno {
		t.Errorf("DefaultAction = %q, want %q (strictest deny-by-default)", sc.DefaultAction, payload.SeccompActionErrno)
	}
	if len(sc.Syscalls) != 0 {
		t.Errorf("zero policy Syscalls = %v, want none (deny every syscall)", sc.Syscalls)
	}
	if len(sc.Architectures) == 0 {
		t.Error("zero policy Architectures is empty; the OCI seccomp filter needs an architecture")
	}
}

func TestSeccompPolicyExplicitAllowAllEscapeHatch(t *testing.T) {
	spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
		payload.SpecRequest{Seccomp: &payload.SeccompPolicy{DefaultAction: payload.SeccompActionAllow}})
	if err != nil {
		t.Fatalf("containerSpec with allow-all policy = %v", err)
	}
	sc := spec.Linux.Seccomp
	if sc.DefaultAction != payload.SeccompActionAllow {
		t.Errorf("DefaultAction = %q, want %q", sc.DefaultAction, payload.SeccompActionAllow)
	}
	if len(sc.Syscalls) != 0 {
		t.Errorf("allow-all escape hatch Syscalls = %v, want none", sc.Syscalls)
	}
}

func TestSeccompPolicyRejectsInvalidPolicies(t *testing.T) {
	badErrnoZero := uint32(0)
	badErrnoBig := uint32(4096)
	goodErrno := uint32(1)
	tests := []struct {
		name   string
		policy *payload.SeccompPolicy
		want   string
	}{
		{
			name:   "unknown_default_action",
			policy: &payload.SeccompPolicy{DefaultAction: "SCMP_ACT_BOGUS"},
			want:   "SCMP_ACT_BOGUS",
		},
		{
			name: "unknown_syscall_action",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{"read"}, Action: "SCMP_ACT_BOGUS"},
			}},
			want: "SCMP_ACT_BOGUS",
		},
		{
			name: "empty_syscall_names",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Action: payload.SeccompActionAllow},
			}},
			want: "names",
		},
		{
			name: "empty_syscall_name",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{""}, Action: payload.SeccompActionAllow},
			}},
			want: "syscall",
		},
		{
			name: "errno_zero",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{"ptrace"}, Action: payload.SeccompActionErrno, ErrnoRet: &badErrnoZero},
			}},
			want: "errno",
		},
		{
			name: "errno_too_large",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{"ptrace"}, Action: payload.SeccompActionErrno, ErrnoRet: &badErrnoBig},
			}},
			want: "4096",
		},
		{
			name: "errno_with_allow_action",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{"read"}, Action: payload.SeccompActionAllow, ErrnoRet: &goodErrno},
			}},
			want: "errno",
		},
		{
			name:   "unknown_architecture",
			policy: &payload.SeccompPolicy{Architectures: []string{"SCMP_ARCH_BOGUS"}},
			want:   "SCMP_ARCH_BOGUS",
		},
		{
			name:   "unknown_flag",
			policy: &payload.SeccompPolicy{Flags: []string{"SECCOMP_FILTER_FLAG_BOGUS"}},
			want:   "SECCOMP_FILTER_FLAG_BOGUS",
		},
		{
			name: "unknown_arg_op",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{"read"}, Action: payload.SeccompActionAllow, Args: []payload.SeccompArg{
					{Index: 0, Op: "SCMP_CMP_BOGUS"},
				}},
			}},
			want: "SCMP_CMP_BOGUS",
		},
		{
			name: "arg_index_out_of_range",
			policy: &payload.SeccompPolicy{Syscalls: []payload.SeccompSyscall{
				{Names: []string{"read"}, Action: payload.SeccompActionAllow, Args: []payload.SeccompArg{
					{Index: 6, Op: "SCMP_CMP_EQ"},
				}},
			}},
			want: "index",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := buildSpec(t, image.ImageConfig{Entrypoint: []string{"/bin/true"}},
				payload.SpecRequest{Seccomp: tt.policy})
			if err == nil {
				t.Fatalf("containerSpec accepted invalid seccomp policy %+v, built %+v", tt.policy, spec)
			}
			if spec != nil {
				t.Fatalf("containerSpec returned a spec alongside its error: %+v", spec)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestPauseContainerCarriesDefaultHardeningAndStaysRunnable(t *testing.T) {
	pause := payload.PauseContainer()
	if pause.OCI == nil || pause.OCI.Process == nil || pause.OCI.Linux == nil {
		t.Fatal("pause container OCI spec is incomplete")
	}
	if !pause.OCI.Process.NoNewPrivileges {
		t.Error("pause container Process.NoNewPrivileges = false, want true")
	}
	if pause.OCI.Linux.Seccomp == nil {
		t.Fatal("pause container Linux.Seccomp is nil; it must carry the default profile")
	}
	if pause.OCI.Linux.Seccomp.DefaultAction != payload.SeccompActionAllow {
		t.Errorf("pause container seccomp DefaultAction = %q, want %q", pause.OCI.Linux.Seccomp.DefaultAction, payload.SeccompActionAllow)
	}
	for _, blocked := range payload.DefaultBlockedSyscalls() {
		for _, needed := range []string{"nanosleep", "clock_nanosleep", "execve", "exit_group", "wait4"} {
			if blocked == needed {
				t.Errorf("default seccomp profile blocks %q, which the pause container's /bin/sh sleep needs", needed)
			}
		}
	}
	if pause.OCI.Linux.Resources == nil || pause.OCI.Linux.Resources.Memory == nil || pause.OCI.Linux.Resources.Pids == nil {
		t.Error("pause container carries no default resource limits")
	}
}
