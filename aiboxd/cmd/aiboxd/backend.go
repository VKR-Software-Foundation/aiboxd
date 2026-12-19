package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"aiboxd/internal/adapters/artifacts"
	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/adapters/firecracker"
	"aiboxd/internal/adapters/kata"
	"aiboxd/internal/adapters/network"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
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
	backendReal = "real"
)

// Demo asset paths, from demo/jailer-net/run.sh. They are DEFAULTS only for
// `-backend=real`, and only because the demo establishes them as the paths it
// proved (run.sh:39-44). Nobody is required to use them: each flag overrides.
//
// They are RELATIVE TO THE ASSET ROOT (-assets-dir), not to the working
// directory: see assetroot.go for the defect that distinction fixes and for why
// the root is a flag rather than the executable's own directory. The flag set
// resolves them at registration time, so an options value is already absolute.
//
// The artifact cache and the jail base have NO demo default: the demo's
// /var/lib/jailer-net-demo and demo/work are one-off locations (run.sh:44,48),
// not a deployment convention, so defaulting to them would name a directory
// root must create in the demo's private tree. They default empty and are
// required when it matters.
const (
	// demoNetNSDir is where `ip netns` keeps its handles on the demo host
	// (run.sh:574 passes it to the jailer; network.defaultNetNSDir is the same
	// path). It is a host convention, not a demo-local path.
	demoNetNSDir = "/var/run/netns"
)

// The jailer's --uid/--gid. demo/jailer-net/run.sh:64-65 defines them once for
// both the jailer and the TAP owner; run.sh:484 creates the TAP owned by
// RUN_UID precisely BECAUSE the jailer drops the VMM to it, and run.sh:725-728
// asserts the running Firecracker's uid equals it.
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
type options struct {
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
	// refusable (resolveAuthToken).
	authToken inputValue

	// gidPolicy is -gid-policy, with its own source tracking for the same
	// reason.
	gidPolicy gidPolicyValue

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
	// request, and capacityOf maps both onto domain.MaxSandboxes's zero value.
	//
	// It is validated in validate() rather than at the admission site so a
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
	policy      domain.UserGroupPolicy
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
// would silently see only its zero value.
func registerFlags(fs *flag.FlagSet) *options {
	return registerFlagsExcept(fs, nil)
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
func registerFlagsExcept(fs *flag.FlagSet, skip []string) *options {
	o := registerSharedFlags(fs)
	registerDemoFlagsExcept(fs, o, skip)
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
func registerSharedFlags(fs *flag.FlagSet) *options {
	o := &options{}
	// The asset root's default is written into the flag VALUE before anything
	// else is registered, so `run -h` and `aiboxd help` show the install path
	// on the flag's own default: line. It is a config value (`assets-dir = "..."`)
	// like any other; the four paths it produces are not, because they are
	// derived (assetroot.go).
	o.assetsDir.value = defaultAssetsDir()
	registerDaemonFlags(fs, o)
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
func registerSandboxGroupFlags(fs *flag.FlagSet) *options {
	o := &options{}
	o.assetsDir.value = defaultAssetsDir()
	registerSandboxAssetFlags(fs, o)
	fs.StringVar(&o.backend, "backend", backendFake,
		"adapter set: fake (in-memory doubles) or real")
	registerGIDPolicyFlag(fs, &o.gidPolicy)
	registerDNSFlag(fs, &o.dns)
	// -config is the ROOT's flag, and it is documented here because this group
	// ACCEPTS it: splitRootConfig moves it into the root's argv from whichever side
	// of the group name it was written, so `sandbox -config X list` is a real
	// spelling and the page has to say so. The registration is for the PAGE only —
	// the value is bound to a throwaway, because the chain reads -config through
	// rootConfig and never through this set.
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
func registerSandboxAssetFlags(fs *flag.FlagSet, o *options) {
	fs.Var(&o.assetsDir, assetsDirFlag,
		"root the default asset paths hang off")
	fs.Var(&o.jailerPath, "jailer", "jailer binary; default under -"+assetsDirFlag)
	fs.Var(&o.execPath, "firecracker", "firecracker binary; default under -"+assetsDirFlag)
	fs.Var(&o.kernelPath, "kernel", "guest kernel; default under -"+assetsDirFlag)
	fs.Var(&o.rootFSPath, "rootfs", "guest rootfs image; default under -"+assetsDirFlag)
}

// registerDaemonFlags binds the flags that select adapters and describe the host.
func registerDaemonFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.backend, "backend", backendFake,
		"adapter set: fake (in-memory doubles) or real")
	// "real only" is NOT repeated on each asset: the group is announced once, at
	// -backend, and printing it seven times is noise in a column. The five
	// registrations (the root and the four paths under it) are shared with the
	// `sandbox` group, so they live in one function.
	registerSandboxAssetFlags(fs, o)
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
	// without a credential from somewhere (resolveAuthToken): this API creates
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

	registerGIDPolicyFlag(fs, &o.gidPolicy)

	// The guest's resolver. Registered through a flag.Value, so
	// `-dns A,B -dns C` accumulates in order instead of keeping the last one.
	registerDNSFlag(fs, &o.dns)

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

// httpEnv is the environment variable consulted when -http was not passed.
//
// It exists for the CLIENT verbs (`aiboxd create`, `list`, `exec`, ...), which
// address a daemon from a shell rather than from a unit file, and a variable is
// the one source that needs no file on disk. It is the same chain `status` reads:
// flag, then variable, then the config file's `http`.
const httpEnv = "AIBOXD_HTTP"

// registerDemoFlags binds the flags that describe `run`: its one sandbox, and
// the listener that decides whether it serves or demonstrates.
//
// They are `run`'s alone. The `sandbox` group never binds a socket and `create`
// has its own -image/-memory/-vcpus, so -http and -image-map on the group would
// document two flags that no verb there acts on; -image/-vcpus/-mem are skipped
// there for the same reason (registerFlagsExcept).
func registerDemoFlags(fs *flag.FlagSet, o *options) {
	registerDemoFlagsExcept(fs, o, nil)
}

// registerDemoFlagsExcept is registerDemoFlags, leaving out the names in skip.
func registerDemoFlagsExcept(fs *flag.FlagSet, o *options, skip []string) {
	if slices.Contains(skip, "image") {
		o.image = ""
	} else {
		fs.StringVar(&o.image, "image", "alpine:3.20", "image reference to launch")
	}
	if slices.Contains(skip, "mem") {
		o.memMiB = 0
	} else {
		fs.IntVar(&o.memMiB, "mem", domain.MinMemoryMiB, "guest memory in MiB")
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

// gidPolicyValue is -gid-policy: an ordinary string flag that also remembers its
// source, so "was it SET?" is answerable after the config file has written to it.
type gidPolicyValue struct {
	raw  string
	from provided
}

func (v *gidPolicyValue) String() string { return v.raw }

func (v *gidPolicyValue) Set(s string) error {
	v.raw = s
	v.from.take(sourceFlag)
	return nil
}

func (v *gidPolicyValue) Get() any { return v.raw }

func (v *gidPolicyValue) set(s string, from source) {
	v.raw = s
	v.from.take(from)
}

func (v *gidPolicyValue) carried(s source) { v.from.take(s) }

// registerGIDPolicyFlag binds -gid-policy.
func registerGIDPolicyFlag(fs *flag.FlagSet, target *gidPolicyValue) {
	target.raw = domain.DefaultUserGroupPolicy.String()
	fs.Var(target, gidPolicyFlag,
		"gid for an image whose User is a bare uid: root or from-uid")
}

// resolveGIDPolicy validates the resolved -gid-policy. Validation, not selection:
// selection is resolveConfig's, and a value from any source is refused here with
// the same error.
func (o *options) resolveGIDPolicy() (domain.UserGroupPolicy, error) {
	return domain.ParseUserGroupPolicy(o.gidPolicy.raw)
}

// authTokenEnv is the environment variable consulted when -auth-token was not
// passed explicitly. It is the same precedence shape as AIBOXD_GID_POLICY: the
// variable applies only when neither the flag nor the config file supplied the
// token.
const authTokenEnv = "AIBOXD_AUTH_TOKEN"

// authTokenFlag is the flag name in one constant, so a rename cannot leave a help
// text or an error naming a flag that no longer exists.
const authTokenFlag = "auth-token"

// authEnabledSummary is what the startup line says about auth: that it is on, and
// NOT what the token is. A single constant so the summary cannot drift into
// printing the secret.
const authEnabledSummary = "auth=bearer-required"

// resolveAuthToken returns the selected token, refusing when NO source supplied
// one.
//
// The selection itself is resolveConfig's: this method reads the value the chain
// left in o.authToken and refuses only on emptiness. An explicitly EMPTY value is
// refused rather than read as "fall back": an explicit empty flag must not be
// answerable by a config file the operator forgot, and a token of spaces is not a
// credential.
//
// THE WRITE HALF LIVES ELSEWHERE (tokenfile.go): this function only says whether
// a token exists. Resolving the credential from the file, generating one, and
// printing its path is startupToken, which is what `run` calls; a reader that
// returns a string cannot also persist one, and a command that only READS
// (`status`) must be able to ask the same question without writing.
//
// The error NAMES the flag, the variable and the config key in the style of
// requireAsset, and it is returned before a listener exists. It never contains the
// token.
//
// A weak-looking value is deliberately NOT rejected: a length or complexity policy
// here would be a guess about the deployment, and an arbitrary minimum invites
// padding a guessable token rather than generating a real one.
func (o *options) resolveAuthToken() (string, error) {
	if strings.TrimSpace(o.authToken.value) == "" {
		return "", fmt.Errorf("-%s is required (or set %s, or %s in the config file): this API "+
			"creates and drives sandboxes as root, so the daemon will not start without a "+
			"shared bearer token. There is no default and no unauthenticated mode",
			authTokenFlag, authTokenEnv, authTokenFlag)
	}
	// The token is returned verbatim: trimming would silently accept a value with
	// leading or trailing space and then compare it against a header that can
	// never carry that space. The check above TRIMS only to decide whether a
	// value was supplied at all.
	return o.authToken.value, nil
}

// resolveAuthTokenOnlyForAPI applies the requirement only when the API is
// actually being served.
//
// `aiboxd run` with no -http runs the CLI demo: it binds no listener, so it has
// nothing to authenticate and demanding a token there would be a lie about what the
// flag protects. The moment a listener is requested, the token is mandatory.
func (o *options) resolveAuthTokenOnlyForAPI(serveAPI bool) error {
	if !serveAPI {
		return nil
	}
	_, err := o.resolveAuthToken()
	return err
}

// validate checks the flag VALUES before anything is constructed, so a bad
// -backend or a missing required path fails startup with the path named rather
// than on the first create.
//
// It deliberately does not touch the filesystem: existence is checked by
// requireAsset, at construction, so this function stays a pure policy check and
// the provisioning tests can call it without a host.
//
// The resolver is NOT checked here: VALIDATING it (and the "nothing usable"
// refusal) needs the host's resolv.conf in the default case, so it has exactly
// one entry point, options.dnsServerList (backend_dns.go), which main calls
// before anything is constructed.
func (o *options) validate() error {
	switch o.backend {
	case backendFake, backendReal:
	default:
		return fmt.Errorf("-backend=%q is not a backend (want %q or %q)", o.backend, backendFake, backendReal)
	}
	// THE NAMESERVERS ARE SYNTAX-CHECKED HERE, without touching the host's
	// resolv.conf. The file is a host fact and is read once, in dnsServerList, by
	// the commands that actually need a guest to resolve; but a name the operator
	// TYPED is a command-line fact, and it must be refused on the same line that
	// carries it — including on a `-h` line, where the help policy says the other
	// flags are still parsed and checked. Otherwise `sandbox stop -h -dns=not-an-ip`
	// answers with a page and the bad value is never mentioned.
	if o.dns.set {
		// parseDNSList is the ONE syntax check for a nameserver list, so the flag,
		// the environment and the config file are refused with the same message.
		// Only the list the operator supplied is checked here: deriving from
		// resolv.conf stays a host read and happens in dnsServerList.
		if _, err := parseDNSList(o.dns.raw, originOf(o.dns.source)); err != nil {
			return err
		}
	}
	// The capacity and jailer-budget values are validated HERE and in memory, with
	// no host probe: they are what the operator typed, so a bad one must be
	// reportable on a `-h` line and on a read-only command, where no host fact is
	// read at all. domain.NewMaxSandboxes owns the negative-value rule so the app
	// and this flag cannot disagree about it.
	if _, err := domain.NewMaxSandboxes(o.maxSandboxes); err != nil {
		return fmt.Errorf("-max-sandboxes: %w", err)
	}
	if o.vmmNoFile < 0 {
		return fmt.Errorf("-vmm-no-file: %d is negative; use 0 to derive it", o.vmmNoFile)
	}
	if o.vmmNoFileCeiling < 0 {
		return fmt.Errorf("-vmm-no-file-ceiling: %d is negative", o.vmmNoFileCeiling)
	}
	return nil
}

// capacityOf is the ONE conversion from the parsed flag to the domain value every
// consumer uses. A second conversion site is how one path ends up enforcing a
// different number than the report states.
func (o *options) capacityOf() (domain.MaxSandboxes, error) {
	return domain.NewMaxSandboxes(o.maxSandboxes)
}

// requireAsset reports a required path that the real backend needs.
//
// It is a hard failure and never a fallback to the fake: -backend=real that
// quietly ran the doubles would be the same defect class as a stale probe in
// demo/jailer-net/run.sh — a run that reports it tested one thing while it
// tested another. The error names the flag and the path so the fix is obvious.
//
// The path it reports is ABSOLUTE: the DEFAULT paths are resolved against
// -assets-dir when the configuration is built (assetroot.go), and an operator's
// own relative value is resolved here, at check time, so the message shows the
// one directory the stat actually looked in.
//
// The error also names -assets-dir, which is the setting that moves the four
// DEFAULTS. Without it a missing default names a file and nothing that would
// change where it was looked for — the operator would have to know that the
// root exists.
func requireAsset(name, value string) error {
	if value == "" {
		return fmt.Errorf("-backend=real needs %s, which is empty; its default comes from "+
			"-%s, so set that root, or set %s directly", name, assetsDirFlag, name)
	}
	if _, err := os.Stat(value); err != nil {
		abs, aerr := filepath.Abs(value)
		if aerr != nil {
			abs = value
		}
		return fmt.Errorf("-backend=real needs %s=%s (absolute: %s; set -%s to move the "+
			"defaults): %w", name, value, abs, assetsDirFlag, err)
	}
	return nil
}

// realAssets is what the real backend must exist before it is constructed.
// The order is the startup report's order: the binaries first, because a
// missing binary is the cheapest failure to explain.
//
// -netns-dir is NOT on this list, and that is the first-run fix. It is the one
// entry that used to be here that `ip netns` creates itself: a host that has never
// had a network namespace has no /var/run/netns, `ip netns add` creates it on first
// use, and demanding it at startup made the first run on a fresh host an error
// about a directory the very next command would have made. The four real assets are
// unchanged and stay fail-closed; the namespace directory is a runtime prerequisite
// and is handled where the namespace is created (ensureNetNSDir, called by `run`).
func (o *options) realAssets() error {
	if problems := o.realAssetProblems(); len(problems) > 0 {
		return problems[0]
	}
	return nil
}

// realAssetProblems is every required path that is missing, in startup order.
//
// It exists for `status`, whose whole value over `run` is that it names ALL the
// missing assets: `run` refuses on the first and an operator fixing them one
// restart at a time is the loop this avoids. `realAssets` is this function's first
// element, so the two cannot disagree about which paths are required.
func (o *options) realAssetProblems() []error {
	var problems []error
	for _, a := range []struct{ name, value string }{
		{"-jailer", o.jailerPath.value},
		{"-firecracker", o.execPath.value},
		{"-kernel", o.kernelPath.value},
		{"-rootfs", o.rootFSPath.value},
		{"-chroot-base", o.chrootBase},
		{"-cache-dir", o.cacheDir},
	} {
		if err := requireAsset(a.name, a.value); err != nil {
			problems = append(problems, err)
		}
	}
	return problems
}

// ensureNetNSDir creates dir when it is absent and returns nil when it already
// exists. mkdir is the syscall, passed in so a test can make it fail with the error
// a read-only or root-owned parent produces.
//
// WHY THIS IS HERE AND NOT IN THE NETWORK ADAPTER. The adapter's own rule is that
// its constructor probes nothing ("a constructor that probed the host would turn a
// configuration problem into a create problem", network.New). The alternative
// placement — the adapter creating the directory inside Attach — would put it after
// the boot decision on a path the create use case has already committed to, and on a
// host where it cannot be created the failure would surface as a half-built
// attachment rather than as a startup refusal. The startup check is where every other
// -backend=real prerequisite is answered, so this is a prerequisite and lives with
// them, one level down from the asset list because it is creatable rather than
// required-to-exist.
//
// The remedy is in the error because "permission denied" alone sends the operator to
// the jailer: what they have to do is create it (as root, which is who runs
// -backend=real) or point -netns-dir somewhere they own.
func ensureNetNSDir(dir string, mkdir func(string, os.FileMode) error) error {
	if dir == "" {
		return fmt.Errorf("-netns-dir is empty; pass the directory `ip netns` keeps its " +
			"namespace handles in, or omit the flag for the default")
	}
	if fi, err := os.Stat(dir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("-netns-dir=%s exists and is not a directory: `ip netns` needs a "+
				"directory to hold its handles. Remove it or pass a different -netns-dir", dir)
		}
		return nil
	}
	if err := mkdir(dir, 0o755); err != nil {
		if fi, serr := os.Stat(dir); serr == nil && fi.IsDir() {
			// Another process (two daemons starting together, or `ip netns`)
			// created it between the stat and the mkdir. That is the outcome this
			// function wants, and reporting it as a failure would refuse a start
			// for a race that resolved correctly.
			return nil
		}
		return fmt.Errorf("create -netns-dir=%s: %w. It is where `ip netns` keeps namespace "+
			"handles, and `ip netns add` creates it on first use — so run this as a user who can "+
			"create %s (for the default %s that is root: it is a tmpfs only root may write), or "+
			"pass -netns-dir with a directory this user can create",
			dir, err, filepath.Dir(dir), demoNetNSDir)
	}
	return nil
}

// vmmIDs is the one uid/gid pair the jailer and the TAP owner share.
//
// It is a named type rather than two loose uint32s so the two call sites cannot
// each pick up a different variable by accident.
type vmmIDs struct {
	uid uint32
	gid uint32
}

// newVMIDs reads -vmm-uid/-vmm-gid ONCE into locals.
//
// THE REASON THIS FUNCTION EXISTS: firecracker.Config.RunUID/RunGID and
// network.Config.VMMUID/VMMGID must be the same values. If they drift, the TAP
// is created owned by one uid and the VMM runs as another; TUNSETIFF then fails
// with EPERM inside the VMM (run.sh:479-484), and the symptom is a guest that
// boots with no NIC. That presents as a guest or kernel bug and costs hours to
// place. One source, read once, passed twice, is what makes drift impossible
// to express rather than merely unlikely.
func (o *options) newVMIDs() vmmIDs {
	return vmmIDs{uid: uint32(o.vmmUID), gid: uint32(o.vmmGID)}
}

// firecrackerConfig returns the runtime adapter's configuration bound to the
// SAME vmmIDs the network adapter is given.
//
// hostHard is this process's hard RLIMIT_NOFILE, and it is a PARAMETER so the
// derivation is testable without a host and so this function stays pure: the
// jailer's budget is min(hostHard, ceiling) when -vmm-no-file did not state one.
func (o *options) firecrackerConfig(ids vmmIDs, hostHard uint64) firecracker.Config {
	return firecracker.Config{
		JailerPath: o.jailerPath.value,
		ExecPath:   o.execPath.value,
		ChrootBase: o.chrootBase,
		NetNSDir:   o.netNSDir,
		// RunUID/RunGID are `ids`, not o.vmmUID/o.vmmGID again: the whole point
		// of passing ids through is that there is one read of the flags.
		RunUID: ids.uid,
		RunGID: ids.gid,
		// The jailer's descriptor budget. It is SET here rather than left empty,
		// because an empty field means the adapter's own pinned default
		// (no-file=4096, run.sh:575) — a constant that takes no account of this
		// host. checkJailerNoFile has already refused a value above hostHard.
		ResourceLimit: fmt.Sprintf("no-file=%d",
			jailerNoFile(uint64(o.vmmNoFile), uint64(o.vmmNoFileCeiling), hostHard)),
	}
}

// networkConfig returns the network adapter's configuration bound to the SAME
// vmmIDs the runtime adapter is given.
func (o *options) networkConfig(ids vmmIDs) network.Config {
	return network.Config{
		// The TAP is created owned by VMMUID because the kernel grants
		// TUNSETIFF to an unprivileged caller only when the device's owner uid
		// matches its euid (run.sh:475-484). This MUST be the jailer's --uid.
		VMMUID:   ids.uid,
		VMMGID:   ids.gid,
		NetNSDir: o.netNSDir,
		// ExecRunner is the production process seam; a test substitutes it.
		Runner: network.ExecRunner{},
	}
}

// buildNetwork is the constructor call, kept out of the wiring function so the
// adapter's own validation error is returned verbatim.
func buildNetwork(cfg network.Config) (*network.Network, error) {
	n, err := network.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct the network adapter: %w", err)
	}
	return n, nil
}

// firecrackerNew and artifactsNew are the other two constructor seams, for the
// same reason as buildNetwork: main's wiring returns the adapter's error without
// rewording it, so a rejected config says which field was wrong.
func firecrackerNew(cfg firecracker.Config) (*firecracker.Runtime, error) {
	rt, err := firecracker.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct the firecracker runtime: %w", err)
	}
	return rt, nil
}

// artifactsConfig binds the artifact store to the parsed backend and the SAME
// gid policy the container spec is resolved under.
//
// KernelPath and GuestRootFSPath are threaded here because the store, not the
// runtime adapter, is what reports the host paths the runtime boots from
// (ports.Artifact). requireAsset checks those two flags at startup; wiring only
// ONE of them — or neither — is what made every create after a successful
// registry pull fail with "firecracker: invalid boot spec: no kernel path":
// the flags were required, validated and then dropped before reaching anything
// that boots. The kernel is the -kernel asset and the rootfs is the kata guest
// image (-rootfs); the OCI image is packed separately and becomes the
// per-sandbox writable disk.
//
// The policy is threaded here and not only into the kata adapter because the
// store creates the default working directory inside every artifact and gives
// it to the image's user (artifacts.ensureWorkingDir). Its resolution is
// domain.ImageConfig.UserIDs with this policy, which is the very call the
// container spec makes; a store with a different policy would give a non-root
// container a directory it cannot write.
//
// resolvers are the SAME list main resolved once and passes to run as `dns`,
// which reaches GuestSpec.DNS and hence CreateSandboxRequest.dns. The store is
// their SECOND consumer: it writes them into each artifact's /etc/resolv.conf,
// which is the file the CONTAINER reads. The agent's own guest-side bind mount
// never reaches the container's mount namespace (artifacts/resolvconf.go), so
// without this hop the container's resolver is whatever the image shipped.
// Threading the same slice is what keeps one decision from becoming two.
func artifactsConfig(o *options, policy domain.UserGroupPolicy, resolvers []string) artifacts.Config {
	return artifacts.Config{
		Root:            o.cacheDir,
		KernelPath:      o.kernelPath.value,
		GuestRootFSPath: o.rootFSPath.value,
		UserGroupPolicy: policy,
		Resolvers:       resolvers,
	}
}

func artifactsNew(cfg artifacts.Config) (*artifacts.Store, error) {
	s, err := artifacts.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct the artifact store: %w", err)
	}
	return s, nil
}

// kataNewAgent is the guest agent. guestPort 0 means kata-agent's own default,
// which is what a deployed guest matches.
func kataNewAgent(guestPort uint32) *kata.Agent { return kata.NewAgent(guestPort) }

// stdinWriter selects the ports.StdinWriter for the backend, or nil when the
// backend has no guest.
//
// It is fileWriter's twin, and for the same reason: the in-memory fake has no
// guest, so a wired writer there would let the stdin route report bytesWritten
// for data that never reached a process — and the SDK would then track an offset
// for a pipe that does not exist. The fake backend gets nil, the route keeps its
// unset branch, and the answer is a TYPED 501 rather than a false success.
//
// The decision is by BACKEND, never by whether the agent happens to implement
// ports.StdinWriter. The fake's agent does not, today; if it ever did, this check
// is what stops a scripted double from answering a real client's stdin.
func stdinWriter(backend string, agent ports.Agent) ports.StdinWriter {
	if backend != backendReal {
		return nil
	}
	w, ok := agent.(ports.StdinWriter)
	if !ok {
		return nil
	}
	return w
}

// fileSystem selects the ports.Agent that the fs/write, fs/read and fs/mkdir
// routes issue their guest commands on, or nil when the backend has no guest.
//
// It mirrors stdinWriter exactly, and for the same reason: the in-memory fake has
// no guest, so a wired agent there would let fs/write write bytes, fs/read answer
// 200 with bytes that came from a scripted double and fs/mkdir report a directory
// that does not exist. All three routes then answer a TYPED 501
// (handlers_fs.go:85-87, handlers_fs_read_mkdir.go:69-71) rather than pretending.
//
// fs/write is on this list because a file write is one exec INSIDE the container.
// It used to have its own selection (fileWriter -> ports.FileWriter -> kata
// CopyFile), which copied into the GUEST's shared directory where no container
// can see it: the route reported success and the file was invisible at the
// requested path. There is no second selection to keep in step any more.
//
// The decision is by BACKEND, never by whether the agent happens to implement
// ports.Agent — the fake's agent does, and it must still yield nil.
func fileSystem(backend string, agent ports.Agent) ports.Agent {
	if backend != backendReal {
		return nil
	}
	return agent
}

// selectStream picks the ports.ExecStreamer for the chosen backend, for the same
// reason the other four ports are selected in one switch.//
// THE DEFECT THIS EXISTS TO PREVENT: Deps.Stream used to be
// newScriptedStreamer(rec) unconditionally. That is a scripted double — it never
// looks at the command and answers "hello\n"/exit 0 then exit 7 — so under
// -backend=real a command in a real Firecracker VM would report the script and
// look like success. A false success is worse than a failure: it makes any "the
// real backend works" claim through this binary false while appearing to confirm
// it.
//
// realAgent may be nil only for the fake backend, where the scripted double is
// the correct answer and the real adapter is never constructed (constructing it
// needs no VM, but handing it over would imply the fake ran on one).
func selectStream(backend string, rec *fake.Recorder, realAgent ports.ExecStreamer) ports.ExecStreamer {
	switch backend {
	case backendReal:
		// The same object the agent port uses: kata.Agent implements both
		// Exec and Start (kata/stream.go:15,72), so one dialler and one exec
		// counter serve the buffered and the streamed paths.
		return realAgent
	default:
		return newScriptedStreamer(rec)
	}
}

// errRealBackendUnavailable is the sentinel for "this binary was asked for the
// real adapters and could not wire them".
var errRealBackendUnavailable = errors.New("real backend unavailable")

// summarize is the startup line for the chosen backend, so a log that merely
// says "listening" cannot hide which adapters are running.
//
// It says that auth is REQUIRED but never what the token is: the startup line
// goes to stderr and, under a service manager, into a log. authEnabledSummary
// is a constant for that reason (TestAuthDoesNotLogTheToken). auth is the one
// line authSummary produced, which names the token's SOURCE — a flag, the
// environment, or the file a generated token was persisted to — and never its
// value.
//
// dns is printed as the RESOLVED list, not the flag: it is the value every
// guest actually receives, and on the derived path no flag was passed at all.
// The addresses are deployment configuration, not secrets.
func (o *options) summarize(ids vmmIDs, dns []string, auth string) string {
	if o.backend == backendFake {
		return "backend=fake (in-memory doubles; no root, no Firecracker, no network) " +
			auth + " dns=" + strings.Join(dns, ",")
	}
	parts := []string{
		"backend=real",
		"assets-dir=" + o.assetsRoot,
		"firecracker=" + o.execPath.value,
		"jailer=" + o.jailerPath.value,
		"kernel=" + o.kernelPath.value,
		"rootfs=" + o.rootFSPath.value,
		"chroot-base=" + o.chrootBase,
		"cache-dir=" + o.cacheDir,
		"netns-dir=" + o.netNSDir,
		fmt.Sprintf("vmm=%d:%d", ids.uid, ids.gid),
		"dns=" + strings.Join(dns, ","),
		auth,
	}
	return strings.Join(parts, " ")
}
