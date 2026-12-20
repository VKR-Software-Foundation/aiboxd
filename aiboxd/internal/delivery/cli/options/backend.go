package options

import (
	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/shared/kernel"
)

// Backend selects which adapters the composition root wires.
const (
	// backendFake wires the in-memory doubles. It is the default because
	// `make conformance` runs the real @vercel/sandbox SDK against this binary
	// with no -backend flag, and what that gate proves is the WIRE layer: the
	// SDK's zod validators against responses the scripted doubles produce. It
	// is not a leftover and not a placeholder — it is the only backend that
	// runs on any host with no root, no Firecracker and no network, which is
	// what makes the conformance run reproducible.
	backendFake = "fake"
	// backendReal wires the Firecracker, network and artifact adapters, which
	// need a privileged host and the demo's assets.
	backendReal = wiring.BackendReal
)

// Demo asset paths, from demo/jailer-net/run.sh. They are DEFAULTS only for
// `-backend=real`, and only because the demo establishes them as the paths it
// proved (the script's FC, JAILER, KERNEL and ROOTFS assignments). Nobody is
// required to use them: each flag overrides.
//
// They are RELATIVE TO THE ASSET ROOT (-assets-dir), not to the working
// directory: see assetroot.go for the defect that distinction fixes and for why
// the root is a flag rather than the executable's own directory. The flag set
// resolves them at registration time, so an options value is already absolute.
//
// The artifact cache and the jail base have NO demo default: the demo's
// /var/lib/jailer-net-demo and demo/work are one-off locations (the script's
// JAIL_BASE and ARTIFACT assignments), not a deployment convention, so
// defaulting to them would name a directory root must create in the demo's
// private tree. They default empty and are required when it matters.
const (
	// demoNetNSDir is where `ip netns` keeps its handles on the demo host
	// (run.sh passes /var/run/netns/$NETNS to the jailer's --netns;
	// network.defaultNetNSDir is the same path). It is a host convention, not a
	// demo-local path.
	demoNetNSDir = "/var/run/netns"
)

// The jailer's --uid/--gid. demo/jailer-net/run.sh defines them once as
// RUN_UID/RUN_GID for both the jailer and the TAP owner; the script creates the
// TAP owned by RUN_UID precisely BECAUSE the jailer drops the VMM to it, and one
// of its STEP2 checks asserts the running Firecracker's uid equals it.
//
// They are the same values on purpose and the wiring must pass ONE pair to both
// adapters — see newVMIDs.
const (
	demoRunUID = 1000
	demoRunGID = 1000
)

// defaultVMMNoFileCeiling bounds a DERIVED -vmm-no-file. It is the same 1048576
// the density design names.
//
// The number is an upper bound, not a target: on a host whose hard limit is
// already below it the daemon's own limit wins, because that is the number the
// daemon can itself sustain.
const defaultVMMNoFileCeiling = 1048576

// options is every flag this command reads, in one struct so the composition
// root can be tested without parsing os.Args.
type Options struct {
	backend string

	// The demo's one sandbox. They live here, next to the flags, because they are
	// flags of `run` like every other: a config key reaches them through the same
	// application loop.
	image   string
	execLin string
	memMiB  int
	vcpus   int

	jailerPath inputValue
	execPath   inputValue
	chrootBase string
	netNSDir   string
	cacheDir   string
	kernelPath inputValue
	rootFSPath inputValue
	// assetsDir is -assets-dir: the root the four DEFAULT asset paths hang off
	// (assetroot.go). It is an inputValue because "was a root supplied" decides
	// whether a relative value is the operator's own (resolved against the
	// working directory, as any operand is) or the install default.
	assetsDir inputValue
	// assetsRoot is assetsDir made absolute, filled by resolveDefaultAssets.
	// Kept separate so the report and the errors name the path that was really
	// used without re-resolving it against a working directory that may have
	// moved since.
	assetsRoot string

	vmmUID uint
	vmmGID uint

	// authToken is the shared bearer token every HTTP request must present.
	// It is the ONLY credential this daemon has, and it is REQUIRED whenever
	// the API is served.
	//
	// It is an inputValue rather than a string so it knows whether it was SET —
	// by this flag, by AIBOXD_AUTH_TOKEN or by the config file — which is what
	// makes "no source supplied one" reportable and an explicit empty value
	// refusable (ResolveAuthToken).
	authToken inputValue

	// gidPolicy is -gid-policy, with its own source tracking for the same
	// reason.
	gidPolicy GIDPolicyValue

	// dns is the guest's resolver list: -dns (comma-separated or repeated),
	// else AIBOXD_DNS, else the config file, else derived from the host's
	// resolv.conf. Resolution, validation and the systemd-resolved-stub refusal
	// live in backend_dns.go.
	dns dnsValue

	// imageMap is -image-map: a JSON image table replacing the embedded one.
	imageMap string

	// httpAddr is -http: the listener address. Its empty value is a meaningful
	// request ("run the demo, serve nothing"), which is why it is an inputValue
	// rather than a plain string.
	httpAddr inputValue

	// maxSandboxes is -max-sandboxes: how many sandboxes this process will hold
	// at once. 0 is UNCAPPED, which is why it is a plain int and not an
	// inputValue: "unconfigured" and "the operator asked for 0" are the same
	// request, and capacityOf maps both onto sandbox.MaxSandboxes's zero value.
	//
	// It is validated in Validate() rather than at the admission site so a
	// negative value fails STARTUP. A daemon that came up and then refused every
	// create would look like a bug in admission rather than a bad flag.
	maxSandboxes int

	// vmmNoFile is -vmm-no-file: the jailer's no-file resource limit, i.e. how
	// many descriptors the VMM may hold. 0 DERIVES it from the daemon's own hard
	// limit, capped by vmmNoFileCeiling, because the two processes must not be
	// sized independently: an fd budget the daemon cannot itself sustain is a
	// number that fails at the moment it is needed.
	vmmNoFile int
	// vmmNoFileCeiling is -vmm-no-file-ceiling: the upper bound on a DERIVED
	// value. It exists so a host with an enormous hard limit does not hand the
	// VMM a number that means nothing; it applies only when vmmNoFile is 0.
	vmmNoFileCeiling int

	// policy and resolvedDNS are what openSandboxDeps RESOLVED, recorded so the
	// values reach every consumer from one derivation: `sandbox create` builds
	// its command from them rather than calling the resolvers a second time,
	// where the second error could only be discarded.
	policy      kernel.UserGroupPolicy
	resolvedDNS []string
}

// registerFlags binds every flag onto fs and returns the options they fill.
//
// It takes a *flag.FlagSet rather than using the global one so a test can parse a
// fixed argv; the `run` command calls it with its own set, so the binary's flags
// and the tested ones are the same declarations and cannot drift.
//
// Callers parse into the RETURNED options, not into a fresh struct: the flag values
// are written through the pointers registerFlags handed the set, so a second struct
