package options

import (
	"flag"
	"slices"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/shared/kernel"
)

// This file binds the daemon's FLAGS — the shared set, the sandbox group's subset,
// the serving-only ones — and the flag.Value types that carry provenance.
//
// It is separate from backend.go, which owns the options struct and the backend
// constants, because registration is what a help page and a parse must agree on:
// the set a page is drawn from and the set the values are read from are the same
// names.

func RegisterFlags(fs *flag.FlagSet) *Options {
	return RegisterFlagsExcept(fs, nil)
}

// registerFlagsExcept is registerFlags with a set of names to LEAVE OUT.
//
// It exists for the `sandbox` group, whose verb owns a name the daemon also binds
// (create's -image and -memory against run's -image and -mem are separate settings
// with separate defaults). Binding both on one set panics; the alternative,
// letting the daemon's win, would silently turn `create -image alpine` into a
// no-op on a set nobody reads. The group therefore names what it will register
// itself and the daemon's copy is never bound on that path.
//
// A name in skip is also removed from the CONFIG KEY table for that path's
// purposes only in the sense that a file key targeting it is not applicable: the
// group registers its own flag under the same name, so a config key lands on the
// caller's value, which is what an operator writing `image = "..."` means.
func RegisterFlagsExcept(fs *flag.FlagSet, skip []string) *Options {
	o := RegisterSharedFlags(fs)
	RegisterDemoFlagsExcept(fs, o, skip)
	return o
}

// registerSharedFlags binds every flag the daemon AND the `sandbox` group both
// take, and nothing that belongs to one of them alone.
//
// The split exists because the two have genuinely different flag sets: -http,
// -auth-token and -image-map describe a SERVED daemon and are inert for a
// one-shot workload; -image/-mem/-vcpus/-exec describe `run`'s single demo
// sandbox and `sandbox create` has its own; and -chroot-base, -cache-dir and
// -netns-dir name a jail only the serving path owns. `sandbox create` therefore
// gets those three from the daemon's set but not from the group's page, which is
// what registerSandboxGroupFlags is for.
func RegisterSharedFlags(fs *flag.FlagSet) *Options {
	o := &Options{}
	// The asset root's default is written into the flag VALUE before anything
	// else is registered, so `run -h` and `aiboxd help` show the install path
	// on the flag's own default: line. It is a config value (`assets-dir = "..."`)
	// like any other; the four paths it produces are not, because they are
	// derived (assetroot.go).
	o.assetsDir.value = defaultAssetsDir()
	RegisterDaemonFlags(fs, o)
	return o
}

// registerSandboxGroupFlags binds the sandbox group's OWN set: the four asset
// paths, -backend, -gid-policy and -dns. Nothing else.
//
// -config is not here: it is the ROOT's flag (rootFlagSet), and registering a
// second copy is how the group came to hold a -config it never read.
// splitRootConfig moves it into the root's argv from whichever side of the group
// name it was written, so `sandbox -config X list` is the same request as
// `-config X sandbox list`.
//
// -auth-token is not here either. It is the API's credential, consumed by
// resolveStartupToken where a socket is bound; no verb of this group binds one.
//
// The daemon flags this list leaves out are the serving surface (-http,
// -image-map), run's single demo sandbox (-image, -mem, -vcpus, -exec) and the
// jail the serving path owns (-chroot-base, -cache-dir, -netns-dir, -vmm-uid,
// -vmm-gid). They are still PARSED by the group, because the group's parse runs
// through resolveConfigWith on the daemon's registration — the same set the
// config file's keys apply to — so `sandbox -http=:1 list` is accepted, inert
// and undocumented rather than a lie on the page. The page is this list.
func RegisterSandboxGroupFlags(fs *flag.FlagSet) *Options {
	o := &Options{}
	o.assetsDir.value = defaultAssetsDir()
	RegisterSandboxAssetFlags(fs, o)
	fs.StringVar(&o.backend, "backend", backendFake,
		"adapter set: fake (in-memory doubles) or real")
	RegisterGIDPolicyFlag(fs, &o.gidPolicy)
	RegisterDNSFlag(fs, &o.dns)
	// -config is the ROOT's flag, and it is documented here because this group
	// ACCEPTS it: splitRootConfig moves it into the root's argv from whichever side
	// of the group name it was written, so `sandbox -config X list` is a real
	// spelling and the page has to say so. The registration is for the PAGE only —
	// the value is bound to a throwaway, because the chain reads -config through
	// RootConfig and never through this set.
	fs.String(configFlag, "", "TOML settings file; either side of the verb")
	return o
}

// registerSandboxAssetFlags binds the asset root and the four paths under it.
//
// "real only" is NOT repeated on each asset: the group is announced once, at
// -backend, and printing it seven times is noise in a column.
//
// -assets-dir comes FIRST in the group because it is what the four below default
// against: a reader who finds a firecracker path whose root they do not recognise
// reads the line above it. Their defaults are empty on the flag set and are
// FILLED by resolveDefaultAssets once the whole chain has been applied — a
// registration-time default could not see a -assets-dir that came from the config
// file.
//
// They are inputValues, not plain strings, because resolution must tell "the
// operator supplied this path" from "this is the default": comparing against the
// default string is wrong for an operator who passes the default path again from a
// unit file.
//
// The daemon and the `sandbox` group both take these, so both register them here:
// one registration, one description, no drift between the two pages.
func RegisterSandboxAssetFlags(fs *flag.FlagSet, o *Options) {
	fs.Var(&o.assetsDir, assetsDirFlag,
		"root the default asset paths hang off")
	fs.Var(&o.jailerPath, "jailer", "jailer binary; default under -"+assetsDirFlag)
	fs.Var(&o.execPath, "firecracker", "firecracker binary; default under -"+assetsDirFlag)
	fs.Var(&o.kernelPath, "kernel", "guest kernel; default under -"+assetsDirFlag)
	fs.Var(&o.rootFSPath, "rootfs", "guest rootfs image; default under -"+assetsDirFlag)
}

// registerDaemonFlags binds the flags that select adapters and describe the host.
func RegisterDaemonFlags(fs *flag.FlagSet, o *Options) {
	fs.StringVar(&o.backend, "backend", backendFake,
		"adapter set: fake (in-memory doubles) or real")
	// "real only" is NOT repeated on each asset: the group is announced once, at
	// -backend, and printing it seven times is noise in a column. The five
	// registrations (the root and the four paths under it) are shared with the
	// `sandbox` group, so they live in one function.
	RegisterSandboxAssetFlags(fs, o)
	fs.StringVar(&o.chrootBase, "chroot-base", "",
		"jailer chroot base; absolute")
	fs.StringVar(&o.cacheDir, "cache-dir", "",
		"OCI cache on a reflink filesystem")
	fs.StringVar(&o.netNSDir, "netns-dir", demoNetNSDir,
		"ip netns handle directory")

	// ONE uid/gid pair, used by BOTH adapters. See newVMIDs for why they cannot
	// be two independent flags.
	fs.UintVar(&o.vmmUID, "vmm-uid", demoRunUID,
		"uid the jailed VMM and the TAP owner run as")
	fs.UintVar(&o.vmmGID, "vmm-gid", demoRunGID,
		"gid the jailed VMM runs as")

	// The bearer token. It has NO default and the daemon will not serve the API
	// without a credential from somewhere (ResolveAuthToken): this API creates
	// and drives VMs as root, and a daemon that authenticated nothing would be
	// open to every local process that can open a socket. With this flag, the
	// environment and the config file all silent, `run` GENERATES one and
	// persists it 0600 (tokenfile.go), printing the PATH and never the value.
	// The value is never logged.
	//
	// Its Usage stays inside the OPTIONS column; the precedence chain and the
	// fail-closed rule are in the README's Design notes.
	fs.Var(&o.authToken, authTokenFlag,
		"bearer token; else "+authTokenEnv+", else a file")

	RegisterGIDPolicyFlag(fs, &o.gidPolicy)

	// The guest's resolver. Registered through a flag.Value, so
	// `-dns A,B -dns C` accumulates in order instead of keeping the last one.
	RegisterDNSFlag(fs, &o.dns)

	// The admission limit. 0 is uncapped, and it is the DEFAULT so the change is
	// inert until an operator states a number: a daemon that capped itself on an
	// unmeasured host would refuse creates for a reason nobody configured.
	fs.IntVar(&o.maxSandboxes, "max-sandboxes", 0,
		"hard cap on live sandboxes; 0 is uncapped")

	// The jailer's descriptor budget. -vmm-no-file=0 DERIVES it from the daemon's
	// hard limit, capped by -vmm-no-file-ceiling: an fd budget the daemon cannot
	// itself sustain is a number that fails at the moment it is needed, and one
	// with no ceiling on a host with a huge limit means nothing.
	fs.IntVar(&o.vmmNoFile, "vmm-no-file", 0,
		"jailer no-file limit; 0 derives min(hard limit, ceiling)")
	fs.IntVar(&o.vmmNoFileCeiling, "vmm-no-file-ceiling", defaultVMMNoFileCeiling,
		"upper bound on a derived -vmm-no-file")
}

// httpFlag is the listener flag's name, in one constant for the same reason as
// authTokenFlag.
const httpFlag = "http"

// HTTPFlagName is the -http flag name, for a verb that reports on it.
func HTTPFlagName() string { return httpFlag }

// httpEnv is the environment variable consulted when -http was not passed.
//
// It exists for the CLIENT verbs (`aiboxd create`, `list`, `exec`, ...), which
// address a daemon from a shell rather than from a unit file, and a variable is
// the one source that needs no file on disk. It is the same chain `status` reads:
// flag, then variable, then the config file's `http`.
const httpEnv = "AIBOXD_HTTP"

// HTTPEnvName is the environment variable consulted when -http was not passed.
func HTTPEnvName() string { return httpEnv }

// registerDemoFlags binds the flags that describe `run`: its one sandbox, and
// the listener that decides whether it serves or demonstrates.
//
// They are `run`'s alone. The `sandbox` group never binds a socket and `create`
// has its own -image/-memory/-vcpus, so -http and -image-map on the group would
// document two flags that no verb there acts on; -image/-vcpus/-mem are skipped
// there for the same reason (registerFlagsExcept).
func RegisterDemoFlags(fs *flag.FlagSet, o *Options) {
	RegisterDemoFlagsExcept(fs, o, nil)
}

// registerDemoFlagsExcept is registerDemoFlags, leaving out the names in skip.
func RegisterDemoFlagsExcept(fs *flag.FlagSet, o *Options, skip []string) {
	if slices.Contains(skip, "image") {
		o.image = ""
	} else {
		fs.StringVar(&o.image, "image", "alpine:3.20", "image reference to launch")
	}
	if slices.Contains(skip, "mem") {
		o.memMiB = 0
	} else {
		fs.IntVar(&o.memMiB, "mem", sandbox.MinMemoryMiB, "guest memory in MiB")
	}
	if slices.Contains(skip, "vcpus") {
		o.vcpus = 0
	} else {
		fs.IntVar(&o.vcpus, "vcpus", 1, "guest vCPU count")
	}
	fs.StringVar(&o.execLin, "exec", "/bin/sh -c true", "command to run in the guest")
	fs.StringVar(&o.imageMap, "image-map", "",
		"JSON image map overriding the built-in table")

	// The listener. It is an inputValue because its EMPTY value is a meaningful
	// request — "run the demo, serve nothing" — rather than an absence to be
	// filled by the environment or the config file.
	fs.Var(&o.httpAddr, httpFlag,
		"API listen address; empty runs the demo instead")
}

// gidPolicyFlag is the flag's name, one constant so a rename cannot leave a
// lookup scanning for a name that no longer exists.
const gidPolicyFlag = "gid-policy"

// GIDPolicyValue is -gid-policy: an ordinary string flag that also remembers its
// source, so "was it SET?" is answerable after the config file has written to it.
//
// It is exported because a test that builds its own flag set has to attach the
// SAME declaration the binary does; a bare string flag would be parsed and
// discarded.
type GIDPolicyValue struct {
	raw  string
	from provided
}

func (v *GIDPolicyValue) String() string { return v.raw }

func (v *GIDPolicyValue) Set(s string) error {
	v.raw = s
	v.from.take(sourceFlag)
	return nil
}

func (v *GIDPolicyValue) Get() any { return v.raw }

func (v *GIDPolicyValue) set(s string, from source) {
	v.raw = s
	v.from.take(from)
}

func (v *GIDPolicyValue) carried(s source) { v.from.take(s) }

// registerGIDPolicyFlag binds -gid-policy.
func RegisterGIDPolicyFlag(fs *flag.FlagSet, target *GIDPolicyValue) {
	target.raw = kernel.DefaultUserGroupPolicy.String()
	fs.Var(target, gidPolicyFlag,
		"gid for an image whose User is a bare uid: root or from-uid")
}
