package resumespike

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// The asset tree's layout, the same relative defaults the daemon derives from
// -assets-dir (internal/adapters/inbound/cli/options/assets/assetroot.go).
const (
	defaultAssetsDir = "/usr/share/aiboxd/assets"

	demoFirecrackerRel = "firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64"
	demoJailerRel      = "firecracker-1.17/release-v1.17.0-x86_64/jailer-v1.17.0-x86_64"
	demoKernelRel      = "kata/root/opt/kata/share/kata-containers/vmlinux.container"
	demoRootFSRel      = "kata/p1.erofs"
)

// errUsage marks a command-line fault, which exits 2.
var errUsage = errors.New("usage")

// Parse reads the spike's argv into Options.
//
// THE FLAG SET IS CLOSED. There is no -config here and the loader refuses it by
// name (configRefusal): the daemon's TOML subset lives in package main of
// cmd/aiboxd and is not importable, so accepting a settings file would mean
// accepting it and ignoring it. Every value it would carry is a flag below, and
// a refusal that names -cache-dir points at the one an operator usually wants.
func Parse(args []string) (Options, error) {
	o := Options{}
	fs, wasConfig := newFlagSet(&o)
	if err := fs.Parse(args); err != nil {
		// A settings file is not part of the closed set: the parse error names
		// only the flag, which teaches nothing. Answer with the reason and the
		// flags that replace it.
		if wasConfig(args, err) {
			return Options{}, fmt.Errorf("%w: %s", errUsage, configRefusal())
		}
		return Options{}, fmt.Errorf("%w: %v", errUsage, err)
	}
	if fs.NArg() > 0 {
		return Options{}, fmt.Errorf("%w: unexpected argument %q", errUsage, fs.Arg(0))
	}
	return o, nil
}

// newFlagSet registers every flag the command reads on a fresh set. It is the
// ONE registration: Parse parses through it and flagKeys lists through it, so
// what the refusal names and what the parser accepts cannot drift.
//
// The second result reports whether the parse failed because -config was written
// — the flag the closed set deliberately does not have.
func newFlagSet(o *Options) (*flag.FlagSet, func([]string, error) bool) {
	fs := flag.NewFlagSet("resume-spike", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.backend, "backend", BackendFake, "adapter set: fake (no KVM) or real (root)")
	fs.StringVar(&o.assetsDir, "assets-dir", defaultAssetsDir, "root the default asset paths hang off")
	fs.StringVar(&o.jailer, "jailer", "", "jailer binary")
	fs.StringVar(&o.firecracker, "firecracker", "", "firecracker binary")
	fs.StringVar(&o.kernel, "kernel", "", "guest kernel")
	fs.StringVar(&o.rootfs, "rootfs", "", "kata guest rootfs image")
	fs.StringVar(&o.chrootBase, "chroot-base", "", "jailer chroot base; absolute")
	fs.StringVar(&o.cacheDir, "cache-dir", "", "OCI cache on a reflink filesystem")
	fs.StringVar(&o.netNSDir, "netns-dir", "/var/run/netns", "ip netns handle directory")
	fs.Func("dns", "guest nameserver; comma-separated or repeated", func(v string) error {
		o.dns = append(o.dns, strings.Split(v, ",")...)
		return nil
	})
	fs.StringVar(&o.gidPolicy, "gid-policy", DefaultUserGroupPolicy.String(),
		"gid for an image whose User is a bare uid")
	fs.StringVar(&o.image, "image", "alpine:3.20", "image reference to launch")
	fs.IntVar(&o.memory, "memory", 0, "guest memory in MiB; 0 uses the default")
	fs.IntVar(&o.vcpus, "vcpus", 0, "guest vCPU count; 0 uses the default")
	fs.StringVar(&o.testID, "test-id", DefaultTestID, "sandbox id the spike uses")
	fs.UintVar(&o.vmmUID, "vmm-uid", 1000, "uid the jailed VMM and the TAP owner run as")
	fs.UintVar(&o.vmmGID, "vmm-gid", 1000, "gid the jailed VMM runs as")
	return fs, func(args []string, err error) bool {
		if err == nil || !strings.Contains(err.Error(), "-config") {
			return false
		}
		for _, a := range args {
			if a == "--" {
				break
			}
			name := strings.TrimLeft(a, "-")
			if name == "config" || strings.HasPrefix(name, "config=") {
				return true
			}
		}
		return false
	}
}

// configRefusal is the one sentence a -config command line gets. It names the
// flag set this command DOES have, derived from the registration rather than
// repeated, so a flag added to the set reaches both the parser and this sentence
// and an operator is never told about a flag that does not exist.
func configRefusal() string {
	return "-config is not a flag of this command: it reads no TOML file. Every " +
		"setting is an explicit flag — pass " + strings.Join(flagKeysInOrder(), ", ") +
		" directly (the value a daemon config holds is usually -cache-dir)"
}

// FlagKeys is the registered flag set, for tests: it is the list the refusal
// above names, so a test can prove the two agree and that -config is absent.
func FlagKeys() map[string]struct{} {
	fs, _ := newFlagSet(&Options{})
	out := map[string]struct{}{}
	fs.VisitAll(func(f *flag.Flag) { out[f.Name] = struct{}{} })
	return out
}

// flagKeysInOrder is flagKeys as the argv spelling, in registration order, for
// the refusal's sentence.
func flagKeysInOrder() []string {
	fs, _ := newFlagSet(&Options{})
	var out []string
	fs.VisitAll(func(f *flag.Flag) { out = append(out, "-"+f.Name) })
	return out
}

// validate refuses a command line the probe cannot honour, before anything is
// created on the host.
func (o *Options) validate() error {
	switch o.backend {
	case BackendFake, backendReal:
	default:
		return fmt.Errorf("%w: -backend=%q is not %q or %q", errUsage, o.backend, BackendFake, backendReal)
	}
	if !SandboxIDValid(o.testID) {
		return fmt.Errorf("%w: -test-id=%q must be 1-%d characters of [A-Za-z0-9.-] "+
			"(no underscore: the jailer refuses one)", errUsage, o.testID, maxSandboxIDLen)
	}
	if _, _, _, err := o.launchSpec(); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if _, err := o.policy(); err != nil {
		return fmt.Errorf("%w: %v", errUsage, err)
	}
	if o.backend == backendReal {
		// The real path cannot invent an asset tree, so a missing path is a
		// mis-stated command line rather than a runtime failure. The four asset
		// paths derive from -assets-dir unless supplied explicitly.
		if strings.TrimSpace(o.assetsDir) == "" &&
			(strings.TrimSpace(o.jailer) == "" || strings.TrimSpace(o.firecracker) == "" ||
				strings.TrimSpace(o.kernel) == "" || strings.TrimSpace(o.rootfs) == "") {
			return fmt.Errorf("%w: -backend=real needs -assets-dir or explicit "+
				"-jailer/-firecracker/-kernel/-rootfs", errUsage)
		}
		jailer, firecracker, kernelPath, rootfs := o.AssetPaths()
		for _, a := range []struct{ name, value string }{
			{"-jailer", jailer},
			{"-firecracker", firecracker},
			{"-kernel", kernelPath},
			{"-rootfs", rootfs},
			{"-chroot-base", o.chrootBase},
			{"-cache-dir", o.cacheDir},
		} {
			if strings.TrimSpace(a.value) == "" {
				return fmt.Errorf("%w: -backend=real needs %s", errUsage, a.name)
			}
		}
		if _, err := o.resolvers(); err != nil {
			return err
		}
	}
	return nil
}

// AssetPaths resolves the four VM asset paths: an explicit flag wins, otherwise
// the path is derived under -assets-dir. It is the one place the spike decides
// where an asset lives, used by validation and by runReal's adapter wiring.
func (o Options) AssetPaths() (jailer, firecracker, kernelPath, rootfs string) {
	return assetOrDefault(o.jailer, o.assetsDir, demoJailerRel),
		assetOrDefault(o.firecracker, o.assetsDir, demoFirecrackerRel),
		assetOrDefault(o.kernel, o.assetsDir, demoKernelRel),
		assetOrDefault(o.rootfs, o.assetsDir, demoRootFSRel)
}

func assetOrDefault(explicit, root, rel string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return ""
	}
	return strings.TrimRight(root, "/") + "/" + rel
}

// launchSpec parses and validates the three per-run launch values in ONE place,
// so validate(), RunProbe and newRealMode cannot disagree about what is legal.
func (o *Options) launchSpec() (ref image.ImageRef, mem sandbox.MemoryMiB, vcpus sandbox.VCPUs, err error) {
	ref, err = image.ParseImageRef(o.image)
	if err != nil {
		return ref, mem, vcpus, fmt.Errorf("-image: %w", err)
	}
	mem, err = sandbox.NewMemoryMiB(orDefault(o.memory, sandbox.MinMemoryMiB))
	if err != nil {
		return ref, mem, vcpus, fmt.Errorf("-memory: %w", err)
	}
	vcpus, err = sandbox.NewVCPUs(orDefault(o.vcpus, 1))
	if err != nil {
		return ref, mem, vcpus, fmt.Errorf("-vcpus: %w", err)
	}
	return ref, mem, vcpus, nil
}

func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// SandboxIDValid mirrors sandbox.validateID's alphabet (through the sandbox
// package, which is its only authority) and adds the spike's name-length budget.
func SandboxIDValid(id string) bool {
	if id == "" || len(id) > maxSandboxIDLen || strings.TrimSpace(id) != id {
		return false
	}
	return sandbox.ValidateSandboxID(id) == nil
}

// Image is the -image value Parse read.
func (o Options) Image() string { return o.image }

// Backend is the -backend value Parse read.
func (o Options) Backend() string { return o.backend }

// CacheDir is the -cache-dir value Parse read.
func (o Options) CacheDir() string { return o.cacheDir }

// TestID is the -test-id value Parse read.
func (o Options) TestID() string { return o.testID }

// The value objects and policies runProbe threads through. They are aliases
// rather than wrappers so a reader can see they are the production types, not
// the spike's private notions of them.
type (
	// Attachment is the network attachment the network port hands back.
	Attachment = sandbox.Attachment
	// UserGroupPolicy is the gid policy for an image whose User is a bare uid.
	UserGroupPolicy = kernel.UserGroupPolicy
)

// DefaultUserGroupPolicy is what the daemon's -gid-policy flag defaults to.
const DefaultUserGroupPolicy = kernel.DefaultUserGroupPolicy

// ParseUserGroupPolicy is kernel.ParseUserGroupPolicy, named here so the spike's
// flag validation and the real adapter construction cannot parse it two ways.
func ParseUserGroupPolicy(s string) (UserGroupPolicy, error) {
	return kernel.ParseUserGroupPolicy(s)
}
