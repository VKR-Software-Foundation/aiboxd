package flags

import (
	"flag"
	"slices"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/dns"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

const (
	configFlag = model.ConfigFlag
	httpFlag   = model.HTTPFlag
	httpEnv    = model.HTTPEnv
)

// RegisterFlags binds every flag onto fs and returns the options they fill.
func RegisterFlags(fs *flag.FlagSet) *model.Options {
	o := &model.Options{}
	RegisterFlagsInto(fs, o)
	return o
}

// RegisterFlagsInto binds every flag onto fs and fills o.
func RegisterFlagsInto(fs *flag.FlagSet, o *model.Options) {
	RegisterFlagsExceptInto(fs, o, nil)
}

// RegisterFlagsExcept binds every flag except skip onto fs and returns the options they fill.
func RegisterFlagsExcept(fs *flag.FlagSet, skip []string) *model.Options {
	o := &model.Options{}
	RegisterFlagsExceptInto(fs, o, skip)
	return o
}

// RegisterFlagsExceptInto binds every flag except skip onto fs and fills o.
func RegisterFlagsExceptInto(fs *flag.FlagSet, o *model.Options, skip []string) {
	RegisterSharedFlagsInto(fs, o)
	RegisterDemoFlagsExcept(fs, o, skip)
}

// RegisterSharedFlagsInto binds every shared flag onto fs and fills o.
func RegisterSharedFlagsInto(fs *flag.FlagSet, o *model.Options) {
	o.AssetsDir.Value = assets.DefaultAssetsDir()
	RegisterDaemonFlags(fs, o)
}

// RegisterSandboxGroupFlagsInto binds the sandbox group's own set onto fs and fills o.
func RegisterSandboxGroupFlagsInto(fs *flag.FlagSet, o *model.Options) {
	o.AssetsDir.Value = assets.DefaultAssetsDir()
	RegisterSandboxAssetFlags(fs, o)
	fs.StringVar(&o.Backend, "backend", model.BackendFake,
		"adapter set: fake (in-memory doubles) or real")
	RegisterGIDPolicyFlag(fs, &o.GIDPolicy)
	dns.RegisterDNSFlag(fs, &o.DNS)
	fs.String(configFlag, "", "TOML settings file; either side of the verb")
}

// RegisterSandboxAssetFlags binds the asset root and the four paths under it.
func RegisterSandboxAssetFlags(fs *flag.FlagSet, o *model.Options) {
	fs.Var(&o.AssetsDir, model.AssetsDirFlag,
		"root the default asset paths hang off")
	fs.Var(&o.JailerPath, "jailer", "jailer binary; default under -"+model.AssetsDirFlag)
	fs.Var(&o.ExecPath, "firecracker", "firecracker binary; default under -"+model.AssetsDirFlag)
	fs.Var(&o.KernelPath, "kernel", "guest kernel; default under -"+model.AssetsDirFlag)
	fs.Var(&o.RootFSPath, "rootfs", "guest rootfs image; default under -"+model.AssetsDirFlag)
}

// RegisterDaemonFlags binds the flags that select adapters and describe the host.
func RegisterDaemonFlags(fs *flag.FlagSet, o *model.Options) {
	fs.StringVar(&o.Backend, "backend", model.BackendFake,
		"adapter set: fake (in-memory doubles) or real")
	RegisterSandboxAssetFlags(fs, o)
	fs.StringVar(&o.ChrootBase, "chroot-base", "",
		"jailer chroot base; absolute")
	fs.StringVar(&o.CacheDir, "cache-dir", "",
		"OCI cache on a reflink filesystem")
	fs.StringVar(&o.NetNSDir, "netns-dir", model.DemoNetNSDir,
		"ip netns handle directory")
	fs.StringVar(&o.FirewallBackend, "firewall-backend", model.FirewallBackendDefault,
		"firewall frontend: iptables, nft or auto")
	fs.UintVar(&o.VMMUID, "vmm-uid", model.DemoRunUID,
		"uid the jailed VMM and the TAP owner run as")
	fs.UintVar(&o.VMMGID, "vmm-gid", model.DemoRunGID,
		"gid the jailed VMM runs as")
	fs.Var(&o.AuthToken, model.AuthTokenFlag,
		"bearer token; else "+model.AuthTokenEnv+", else a file")
	if o.TokenFile.Value == "" {
		o.TokenFile.Value = assets.DefaultTokenPath()
	}
	fs.Var(&o.TokenFile, model.TokenFileFlag,
		"bearer token file; default /var/lib/aiboxd/token")
	RegisterGIDPolicyFlag(fs, &o.GIDPolicy)
	dns.RegisterDNSFlag(fs, &o.DNS)
	fs.IntVar(&o.MaxSandboxes, "max-sandboxes", 0,
		"hard cap on live sandboxes; 0 is uncapped")
	fs.IntVar(&o.VMMNoFile, "vmm-no-file", 0,
		"jailer no-file limit; 0 derives min(hard limit, ceiling)")
	fs.IntVar(&o.VMMNoFileCeiling, "vmm-no-file-ceiling", model.DefaultVMMNoFileCeiling,
		"upper bound on a derived -vmm-no-file")
}

// RegisterConnectionFlagsInto binds only the flags a client verb needs to reach
// a running daemon: address, credential, token file and config.
func RegisterConnectionFlagsInto(fs *flag.FlagSet) {
	var o model.Options
	fs.Var(&o.HTTPAddr, httpFlag,
		"API listen address; empty runs the demo instead")
	fs.Var(&o.AuthToken, model.AuthTokenFlag,
		"bearer token; else "+model.AuthTokenEnv+", else a file")
	if o.TokenFile.Value == "" {
		o.TokenFile.Value = assets.DefaultTokenPath()
	}
	fs.Var(&o.TokenFile, model.TokenFileFlag,
		"bearer token file; default /var/lib/aiboxd/token")
	fs.String(configFlag, "", "TOML settings file; before or after the command")
}

// HTTPFlagName is the -http flag name, for a verb that reports on it.
func HTTPFlagName() string { return httpFlag }

// HTTPEnvName is the environment variable consulted when -http was not passed.
func HTTPEnvName() string { return httpEnv }

// RegisterDemoFlags binds the flags that describe `run`.
func RegisterDemoFlags(fs *flag.FlagSet, o *model.Options) {
	RegisterDemoFlagsExcept(fs, o, nil)
}

// RegisterDemoFlagsExcept is RegisterDemoFlags, leaving out the names in skip.
func RegisterDemoFlagsExcept(fs *flag.FlagSet, o *model.Options, skip []string) {
	if slices.Contains(skip, "image") {
		o.Image = ""
	} else {
		fs.StringVar(&o.Image, "image", "alpine:3.20", "image reference to launch")
	}
	if slices.Contains(skip, "mem") {
		o.MemMiB = 0
	} else {
		fs.IntVar(&o.MemMiB, "mem", sandbox.MinMemoryMiB, "guest memory in MiB")
	}
	if slices.Contains(skip, "vcpus") {
		o.VCPUs = 0
	} else {
		fs.IntVar(&o.VCPUs, "vcpus", 1, "guest vCPU count")
	}
	fs.StringVar(&o.ExecLin, "exec", "/bin/sh -c true", "command to run in the guest")
	fs.StringVar(&o.ImageMap, "image-map", "",
		"JSON image map overriding the built-in table")
	fs.Var(&o.HTTPAddr, httpFlag,
		"API listen address; empty runs the demo instead")
}

// RegisterGIDPolicyFlag binds -gid-policy.
func RegisterGIDPolicyFlag(fs *flag.FlagSet, target *model.GIDPolicyValue) {
	target.Raw = kernel.DefaultUserGroupPolicy.String()
	fs.Var(target, model.GIDPolicyFlag,
		"gid for an image whose User is a bare uid: root or from-uid")
}
