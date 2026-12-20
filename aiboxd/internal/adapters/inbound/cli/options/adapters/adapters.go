package adapters

import (
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/jailer"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/shared/kernel"
	"aiboxd/internal/testkit/fake"
)

// FirecrackerConfig returns the runtime adapter's configuration bound to the
// SAME VMIDs the network adapter is given.
func FirecrackerConfig(o *model.Options, uid, gid uint32, hostHard uint64) firecracker.Config {
	return firecracker.Config{
		JailerPath: o.JailerPath.Value,
		ExecPath:   o.ExecPath.Value,
		ChrootBase: o.ChrootBase,
		NetNSDir:   o.NetNSDir,
		RunUID:     uid,
		RunGID:     gid,
		ResourceLimit: fmt.Sprintf("no-file=%d",
			jailer.JailerNoFile(uint64(o.VMMNoFile), uint64(o.VMMNoFileCeiling), hostHard)),
	}
}

// NetworkConfig returns the network adapter's configuration bound to the SAME
// VMIDs the runtime adapter is given.
func NetworkConfig(o *model.Options, uid, gid uint32) network.Config {
	return network.Config{
		VMMUID:   uid,
		VMMGID:   gid,
		NetNSDir: o.NetNSDir,
		Runner:   network.ExecRunner{},
	}
}

// ArtifactsConfig binds the artifact store to the parsed backend and the SAME
// gid policy the container spec is resolved under.
func ArtifactsConfig(o *model.Options, policy kernel.UserGroupPolicy, resolvers []string) artifacts.Config {
	return artifacts.Config{
		Root:            o.CacheDir,
		KernelPath:      o.KernelPath.Value,
		GuestRootFSPath: o.RootFSPath.Value,
		UserGroupPolicy: policy,
		Resolvers:       resolvers,
	}
}

// FileSystem selects the cmdp.GuestAgent for the chosen backend.
func FileSystem(backend string, agent cmdp.GuestAgent) cmdp.GuestAgent {
	if backend != model.BackendReal {
		return nil
	}
	return agent
}

// SelectStream picks the cmdp.ExecStreamer for the chosen backend.
func SelectStream(backend string, rec *fake.Recorder, realAgent cmdp.ExecStreamer) cmdp.ExecStreamer {
	return wiring.SelectStream(backend, rec, realAgent)
}

// ErrRealBackendUnavailable is the sentinel for "this binary was asked for the
// real adapters and could not wire them".
var ErrRealBackendUnavailable = errors.New("real backend unavailable")

// Summarize is the startup line for the chosen backend.
func Summarize(o *model.Options, uid, gid uint32, dns []string, auth string) string {
	if o.Backend == model.BackendFake {
		return "backend=fake (in-memory doubles; no root, no Firecracker, no network) " +
			auth + " dns=" + strings.Join(dns, ",")
	}
	parts := []string{
		"backend=real",
		"assets-dir=" + o.AssetsRoot,
		"firecracker=" + o.ExecPath.Value,
		"jailer=" + o.JailerPath.Value,
		"kernel=" + o.KernelPath.Value,
		"rootfs=" + o.RootFSPath.Value,
		"chroot-base=" + o.ChrootBase,
		"cache-dir=" + o.CacheDir,
		"netns-dir=" + o.NetNSDir,
		fmt.Sprintf("vmm=%d:%d", uid, gid),
		"dns=" + strings.Join(dns, ","),
		auth,
	}
	return strings.Join(parts, " ")
}
