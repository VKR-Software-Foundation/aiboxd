package main

import (
	agentgrpc "kata-agent-probe/internal/kata/protocols/grpc"
)

// containerRootfsMount is where the container's ext4 storage is mounted in
// the guest. Root.Path must equal this: the agent bind-mounts Root.Path into
// the OCI bundle, it does not interpret it inside the container.
const containerRootfsMount = "/run/kata-containers/rootfs"

// containerStorage describes demo/work/alpine.ext4, which Firecracker exposes
// as the second virtio-mmio drive, /dev/vdb.
func containerStorage() *agentgrpc.Storage {
	return &agentgrpc.Storage{
		Driver:     "mmioblk",
		Source:     "/dev/vdb",
		Fstype:     "ext4",
		MountPoint: containerRootfsMount,
		Options:    []string{"rw"},
	}
}

func defaultEnv() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/root",
		"TERM=xterm",
	}
}

func defaultCapabilities() *agentgrpc.LinuxCapabilities {
	// Exactly Moby's default set (daemon/pkg/oci/caps/defaults.go,
	// DefaultCapabilities). This is the list Kata's own runtime receives for
	// an unprivileged container.
	//
	// CAP_NET_RAW is in it, and was missing from this probe's list. Kata only
	// applies the sets the OCI spec names:
	//
	//	kata-containers 4.4.0, src/agent/rustjail/src/capabilities.rs,
	//	restrict_bounding_set:
	//	    let allowed_bounding = to_capshashset(cfd_log, caps.bounding());
	//	    for c in all.difference(&allowed_bounding) {
	//	        caps::drop(None, CapSet::Bounding, *c)?;
	//	    }
	//
	// so a capability absent here is absent in the container, and `ping`
	// (which opens SOCK_RAW) cannot run at all.
	caps := []string{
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
	return &agentgrpc.LinuxCapabilities{
		Bounding:    caps,
		Effective:   caps,
		Permitted:   caps,
		Inheritable: caps,
		Ambient:     caps,
	}
}

// buildContainerSpec assembles the minimal OCI spec CreateContainer accepts.
// No network namespace: the VM has no NIC.
func buildContainerSpec(args []string, env []string) *agentgrpc.Spec {
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.Spec{
		Version: "1.0.0",
		Root: &agentgrpc.Root{
			Path: containerRootfsMount,
		},
		Process: &agentgrpc.Process{
			Terminal:     false,
			Args:         args,
			Env:          env,
			Cwd:          "/",
			Capabilities: defaultCapabilities(),
			// kata-agent.service sets LimitNOFILE=1073741824. An inherited fd
			// table that large makes the exec child's fork() fail with ENOMEM,
			// so exec processes get a sane limit.
			Rlimits: []*agentgrpc.POSIXRlimit{
				{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
			},
			User: &agentgrpc.User{
				UID: 0,
				GID: 0,
			},
		},
		Mounts: []*agentgrpc.Mount{
			{Destination: "/proc", Source: "proc", Type: "proc", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
			{Destination: "/sys", Source: "sysfs", Type: "sysfs", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
			{Destination: "/dev", Source: "tmpfs", Type: "tmpfs", Options: []string{"nosuid", "mode=755", "size=65536k"}},
			{Destination: "/dev/pts", Source: "devpts", Type: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
			{Destination: "/dev/shm", Source: "shm", Type: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=1777", "size=65536k"}},
			{Destination: "/dev/mqueue", Source: "mqueue", Type: "mqueue", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
		},
		Linux: &agentgrpc.Linux{
			Namespaces: []*agentgrpc.LinuxNamespace{
				{Type: "mount"},
				{Type: "ipc"},
				{Type: "uts"},
			},
		},
	}
}

func buildExecProcess(bin string, args []string) *agentgrpc.Process {
	return &agentgrpc.Process{
		Terminal:     false,
		Args:         append([]string{bin}, args...),
		Env:          defaultEnv(),
		Cwd:          "/",
		Capabilities: defaultCapabilities(),
		Rlimits: []*agentgrpc.POSIXRlimit{
			{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
		},
		User: &agentgrpc.User{
			UID: 0,
			GID: 0,
		},
	}
}
