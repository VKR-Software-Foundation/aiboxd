package adapters

import (
	"fmt"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/jailer"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/shared/kernel"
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
		Cgroup: firecracker.SelfCgroupConfig(),
	}
}

// NetworkConfig returns the network adapter's configuration bound to the SAME
// VMIDs the runtime adapter is given.
//
// FirewallBackend is passed through, never resolved here: the egress slice owns the
// probe and the preference, so one package decides which frontend a host uses.
func NetworkConfig(o *model.Options, uid, gid uint32) network.Config {
	return network.Config{
		VMMUID:          uid,
		VMMGID:          gid,
		NetNSDir:        o.NetNSDir,
		FirewallBackend: o.FirewallBackend,
		Runner:          network.ExecRunner{},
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
		"firewall-backend=" + o.FirewallBackend,
		fmt.Sprintf("vmm=%d:%d", uid, gid),
		"dns=" + strings.Join(dns, ","),
		auth,
	}
	return strings.Join(parts, " ")
}
