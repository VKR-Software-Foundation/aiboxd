package payload

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"fmt"
	"strings"

	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// SpecRequest is the caller's half of a container spec: what it supplies on
// top of the image. Args, when non-empty, REPLACE the image's
// Entrypoint ++ Cmd (OCI/runc semantics — replaced, not appended). Env is
// merged after the image's and wins on a duplicate key. GIDPolicy decides the
// gid for an image whose User names only a uid; its zero value is
// kernel.GIDRoot, the backend default. Caps is the explicit capability policy;
// nil keeps the compatibility default (the Moby default set), while a non-nil
// value grants the essential baseline plus only the requested optional/extra
// capabilities.
//
// NoNewPrivileges defaults to true when nil; a pointer to false is the explicit
// opt-out. Seccomp nil means the default hardened deny-list profile, not "no
// seccomp"; a non-nil policy is explicit (its zero value is deny-by-default).
// Resources nil means the default cgroup limits derived from the sandbox
// memory/CPU defaults; a non-nil policy is validated and overrides them.
type SpecRequest struct {
	Args            []string
	Env             []string
	GIDPolicy       kernel.UserGroupPolicy
	Caps            *CapabilityPolicy
	NoNewPrivileges *bool
	Seccomp         *SeccompPolicy
	Resources       *ResourceLimits
}

// Environment is the process environment for container init. An exec process
// may override it through ExecProcess; container init gets this set.
func defaultEnv() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/root",
		"TERM=xterm",
	}
}

// containerSpec is the ONLY function that constructs an OCI Spec. A second
// spec literal is how the capability list gets re-typed and drifts, so
// TestSpecIsBuiltInExactlyOnePlace parses this package and enforces it.
//
// It translates an image config plus the caller's request into what
// kata-agent applies. The agent never sees the image (it unmarshals req.OCI
// into oci_spec::runtime::Spec), so everything the image meant has to be
// decided here:
//
//   - Args: the caller's args REPLACE Entrypoint ++ Cmd when present, per
//     OCI/runc semantics. Appending would turn "run ls in this image" into
//     "<entrypoint> <cmd> ls". Neither empty is an error: an image with no
//     command is not runnable.
//   - Env: image env first in image order, then the caller's, which wins on a
//     duplicate key. Order matters because a bare command is resolved through
//     PATH entries in order, and a duplicate key left twice would leave the
//     winner to whoever reads the environment last. When both sides are empty
//     the proven demo defaults are used, so an image-less container keeps the
//     environment the demo ran with.
//   - Cwd: WorkingDir, else "/".
//   - User: numeric forms are parsed; a name is a named error rather than a
//     fallback to root (see image.ImageConfig.UserIDs). The uid-only form's
//     gid comes from the configured policy (req.GIDPolicy).
//   - Capabilities: NOT from the image. An OCI image config carries no
//     capability set, and kata applies only what the spec names, so the Moby
//     default set is ours to keep unless req.Caps selects an explicit policy.
func containerSpec(cfg image.ImageConfig, req SpecRequest) (*agentgrpc.Spec, error) {
	args, err := imageArgs(cfg, req.Args)
	if err != nil {
		return nil, err
	}
	env, err := imageEnv(cfg.Env, req.Env)
	if err != nil {
		return nil, err
	}
	uid, gid, err := cfg.UserIDs(req.GIDPolicy)
	if err != nil {
		return nil, err
	}
	caps, err := capabilitiesFor(req.Caps)
	if err != nil {
		return nil, err
	}
	seccomp, err := seccompToOCI(req.Seccomp)
	if err != nil {
		return nil, err
	}
	resources, err := resourcesToOCI(req.Resources)
	if err != nil {
		return nil, err
	}
	noNewPrivileges := true
	if req.NoNewPrivileges != nil {
		noNewPrivileges = *req.NoNewPrivileges
	}

	return &agentgrpc.Spec{
		Version: "1.0.0",
		Root: &agentgrpc.Root{
			Path: containerRootfsMount,
		},
		Process: &agentgrpc.Process{
			Terminal:        false,
			Args:            args,
			Env:             env,
			Cwd:             cfg.WorkDir(),
			NoNewPrivileges: noNewPrivileges,
			// Capabilities are deliberately not derived from cfg: see above.
			Capabilities: caps,
			// kata-agent.service sets LimitNOFILE=1073741824. An inherited fd
			// table that large makes the exec child's fork() fail with ENOMEM,
			// so exec processes get a sane limit.
			Rlimits: []*agentgrpc.POSIXRlimit{
				{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
			},
			User: &agentgrpc.User{UID: uid, GID: gid},
		},
		Mounts: []*agentgrpc.Mount{
			{Destination: "/proc", Source: "proc", Type: "proc", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
			{Destination: "/sys", Source: "sysfs", Type: "sysfs", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
			{Destination: "/dev", Source: "tmpfs", Type: "tmpfs", Options: []string{"nosuid", "mode=755", "size=65536k"}},
			{Destination: "/dev/pts", Source: "devpts", Type: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
			{Destination: "/dev/shm", Source: "shm", Type: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=1777", "size=65536k"}},
			{Destination: "/dev/mqueue", Source: "mqueue", Type: "mqueue", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
		},
		// No pid namespace: SandboxPidns on the request injects one, and a
		// pathless pid namespace here is what made exec fail.
		Linux: &agentgrpc.Linux{
			Namespaces: []*agentgrpc.LinuxNamespace{
				{Type: "mount"},
				{Type: "ipc"},
				{Type: "uts"},
			},
			Seccomp:   seccomp,
			Resources: resources,
		},
	}, nil
}

// imageArgs resolves the argv: caller args replace, image args are the
// fallback, and neither being present is a named error.
func imageArgs(cfg image.ImageConfig, callerArgs []string) ([]string, error) {
	if len(callerArgs) > 0 {
		return append([]string(nil), callerArgs...), nil
	}
	args := cfg.Command()
	if len(args) == 0 {
		return nil, fmt.Errorf("%w: the image's Entrypoint and Cmd are both empty and the "+
			"caller supplied no args, so there is no process to run; an empty argv would "+
			"reach the guest as a failure that names nothing", image.ErrEmptyCommand)
	}
	return args, nil
}

// imageEnv merges the image environment with the caller's. Image entries keep
// their first-seen order; a caller entry for the same key replaces the value in
// place, and caller-only keys are appended in caller order.
func imageEnv(imageEnv, callerEnv []string) ([]string, error) {
	if err := (image.ImageConfig{Env: imageEnv}).Validate(); err != nil {
		return nil, fmt.Errorf("image env: %w", err)
	}
	if err := (image.ImageConfig{Env: callerEnv}).Validate(); err != nil {
		return nil, fmt.Errorf("request env: %w", err)
	}
	if len(imageEnv) == 0 && len(callerEnv) == 0 {
		return defaultEnv(), nil
	}

	out := make([]string, 0, len(imageEnv)+len(callerEnv))
	pos := make(map[string]int, len(imageEnv)+len(callerEnv))
	for _, kv := range imageEnv {
		key, _, _ := strings.Cut(kv, "=")
		pos[key] = len(out)
		out = append(out, kv)
	}
	for _, kv := range callerEnv {
		key, _, _ := strings.Cut(kv, "=")
		if at, ok := pos[key]; ok {
			out[at] = kv
			continue
		}
		pos[key] = len(out)
		out = append(out, kv)
	}
	return out, nil
}
