package payload

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"fmt"

	"aiboxd/internal/shared/image"
)

// containerRootfsMount is where the container's ext4 storage is mounted in the
// guest. Spec.Root.Path must equal it: the agent bind-mounts Root.Path into the
// OCI bundle and never interprets it inside the container.
const containerRootfsMount = "/run/kata-containers/rootfs"

// containerDevice is the guest block device carrying the container rootfs.
// Firecracker exposes it as the second virtio-mmio drive; /dev/vda is the guest
// OS, so using vda here would try to mount the running system as a container.
const containerDevice = "/dev/vdb"

// PauseContainerID is the id of the container that creates the shared pid
// namespace. ExecProcess needs a pid namespace with a path, and the agent only
// produces one once a container has registered /proc/<pid>/ns/pid.
const PauseContainerID = "pause-0"

// ContainerID is the id of the one real container this adapter creates per VM.
//
// Container identity: the pause and real
// containers are created once per VM, but command.Command carries no container
// id, so a second Exec has nothing to name a different container with. One
// sandbox currently means exactly one container, and every Exec targets this
// one. Multi-container sandboxes need a container id on the command, which is a
// port change and is deliberately NOT made here.
const ContainerID = "ctr-1"

// AgentService is the ttrpc service name every kata-agent RPC is addressed to
// (agent_ttrpc.pb.go:58, srv.RegisterService("grpc.AgentService", ...)).
const AgentService = "grpc.AgentService"

// ContainerStorage is the container rootfs storage: the ext4 image Firecracker
// exposes as /dev/vdb.
func ContainerStorage() *agentgrpc.Storage {
	return &agentgrpc.Storage{
		Driver:     "mmioblk",
		Source:     containerDevice,
		Fstype:     "ext4",
		MountPoint: containerRootfsMount,
		Options:    []string{"rw"},
	}
}

// PauseContainer builds the container that holds the shared pid namespace. It
// starts first and must not set SandboxPidns: it is the one creating the
// namespace ExecProcess later joins.
//
// The pause container is not an image workload: it runs a fixed sleep so the
// pid namespace it registers stays alive. It therefore carries an empty
// ImageConfig and an explicit argv, and it passes through the same builder so
// there is still exactly one Spec literal.
func PauseContainer() *agentgrpc.CreateContainerRequest {
	req := &agentgrpc.CreateContainerRequest{
		ContainerId: PauseContainerID,
		Storages:    []*agentgrpc.Storage{ContainerStorage()},
	}
	spec, _ := containerSpec(image.ImageConfig{}, SpecRequest{Args: pauseArgs()})
	req.OCI = spec
	return req
}

// pauseArgs is the argv the pause container runs. Like the builder's other
// inputs it cannot fail: the string is a constant, never caller data.
func pauseArgs() []string { return []string{"/bin/sh", "-c", "sleep 3600"} }

// CreateContainer builds the real container's request. SandboxPidns must be
// true: with a sandbox pid namespace already registered, the agent injects a
// namespace carrying /proc/<pause-pid>/ns/pid, and ExecProcess then joins it
// with setns(2). Without it the exec child runs unshare(CLONE_NEWPID) and the
// subsequent fork from the agent's multithreaded tokio runtime fails — the demo
// saw EINVAL joining pidns, then ENOMEM forking.
//
// args defaults to the demo's placeholder shell, because a container is created
// before its real work is exec'd: an empty argv is not runnable (the builder
// refuses it), so the no-args call means "create it with something that exits".
// Callers that have the image's config should use CreateContainerFromImage,
// where an empty command is an error rather than a substitution.
func CreateContainer(containerID string, args []string) *agentgrpc.CreateContainerRequest {
	if len(args) == 0 {
		args = defaultContainerArgs()
	}
	req := &agentgrpc.CreateContainerRequest{
		ContainerId:  containerID,
		Storages:     []*agentgrpc.Storage{ContainerStorage()},
		SandboxPidns: true,
	}
	spec, _ := containerSpec(image.ImageConfig{}, SpecRequest{Args: args})
	req.OCI = spec
	return req
}

// defaultContainerArgs is the argv CreateContainer substitutes when the caller
// supplied none: the placeholder the demo created its container with. It is a
// constant slice, so passing it to the builder cannot fail.
func defaultContainerArgs() []string { return []string{"/bin/sh", "-c", "echo container-created"} }

// CreateContainerFromImage is CreateContainer for a caller who has the image's
// config blob. The spec is the only difference: the request, the storage and
// SandboxPidns are identical, so an image-driven container is not a second
// code path that can drift from the proven one.
//
// It returns the builder's error unchanged. In particular a named user and an
// empty command are errors, not a degraded spec: no request is returned, so a
// caller that ignores the error sends nothing rather than a container that
// runs as a user the image did not ask for.
func CreateContainerFromImage(containerID string, cfg image.ImageConfig, req SpecRequest) (*agentgrpc.CreateContainerRequest, error) {
	spec, err := containerSpec(cfg, req)
	if err != nil {
		return nil, fmt.Errorf("build container %q spec: %w", containerID, err)
	}
	return &agentgrpc.CreateContainerRequest{
		ContainerId:  containerID,
		Storages:     []*agentgrpc.Storage{ContainerStorage()},
		OCI:          spec,
		SandboxPidns: true,
	}, nil
}
