package options

import (
	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/auth"
	"aiboxd/internal/adapters/inbound/cli/options/config"
	"aiboxd/internal/adapters/inbound/cli/options/dns"
	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/help"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/shared/kernel"
)

// Options is every flag this command reads.
type Options struct {
	model.Options
}

// VMIDs is the one uid/gid pair the jailer and the TAP owner share.
type VMIDs struct {
	uid uint32
	gid uint32
}

type dnsValue = model.DNSValue

// Type aliases for the moved option types.
type (
	RootConfig           = config.RootConfig
	Doc                  = config.Doc
	Value                = config.Value
	EnvLookup            = config.EnvLookup
	TokenSource          = auth.TokenSource
	TokenFileState       = auth.TokenFileState
	SandboxCreateOptions = model.SandboxCreateOptions
	GIDPolicyValue       = model.GIDPolicyValue
	SandboxVerbFlags     = flags.SandboxVerbFlags
	Section              = help.Section
)

// Re-exported constants.
const (
	DemoFirecrackerRel = assets.DemoFirecrackerRel
	DemoJailerRel      = assets.DemoJailerRel
	DemoKernelRel      = assets.DemoKernelRel
	DemoRootFSRel      = assets.DemoRootFSRel
)

const (
	KindString = config.KindString
	KindInt    = config.KindInt
	KindArray  = config.KindArray
	KindBool   = config.KindBool
)

const (
	ExitOK    = model.ExitOK
	ExitFail  = model.ExitFail
	ExitUsage = model.ExitUsage
)

const (
	BackendFake = model.BackendFake
	BackendReal = model.BackendReal
)

const (
	AuthEnabledSummary = auth.AuthEnabledSummary
	HelpWrapColumn     = help.HelpWrapColumn
	JSONFlagName       = config.JSONFlagName
	LockFileName       = ".aiboxd.lock"
	RootSummary        = help.RootSummary
	RootUsageLine      = help.RootUsageLine
	SandboxQuietFlag   = flags.SandboxQuietFlag
	TokenRandBytes     = auth.TokenRandBytes
)

const (
	TokenNone      = auth.TokenNone
	TokenFlag      = auth.TokenFlag
	TokenEnv       = auth.TokenEnv
	TokenConfig    = auth.TokenConfig
	TokenFile      = auth.TokenFile
	TokenGenerated = auth.TokenGenerated
)

// Re-exported sentinel values.
var (
	ErrUsage               = model.ErrUsage
	ErrSystemdResolvedStub = dns.ErrSystemdResolvedStub
	ResolvConfPathVar      = dns.ResolvConfPathVar
)

// SplitExecLine splits a command line into argv tokens with quoting and
// backslash escaping and no shell expansion.
func SplitExecLine(line string) ([]string, error) { return flags.SplitExecLine(line) }

// SystemdResolvedUpstreamPath is the fallback resolv.conf read when the
// primary file names only loopback nameservers.
func SystemdResolvedUpstreamPath() string { return dns.SystemdResolvedUpstreamPathVar }

// SetTestSystemdResolvedUpstreamPath points the fallback at path and returns a restore func.
func SetTestSystemdResolvedUpstreamPath(p string) func() {
	prev := dns.SystemdResolvedUpstreamPathVar
	dns.SystemdResolvedUpstreamPathVar = p
	return func() { dns.SystemdResolvedUpstreamPathVar = prev }
}

// The 22 read-only accessors.

func (o *Options) Backend() string                { return o.Options.Backend }
func (o *Options) Image() string                  { return o.Options.Image }
func (o *Options) ChrootBase() string             { return o.Options.ChrootBase }
func (o *Options) NetNSDir() string               { return o.Options.NetNSDir }
func (o *Options) CacheDir() string               { return o.Options.CacheDir }
func (o *Options) AssetsRoot() string             { return o.Options.AssetsRoot }
func (o *Options) MaxSandboxes() int              { return o.Options.MaxSandboxes }
func (o *Options) VMMNoFile() int                 { return o.Options.VMMNoFile }
func (o *Options) VMMNoFileCeiling() int          { return o.Options.VMMNoFileCeiling }
func (o *Options) HTTPAddr() string               { return o.Options.HTTPAddr.Value }
func (o *Options) JailerPath() string             { return o.Options.JailerPath.Value }
func (o *Options) FirecrackerPath() string        { return o.Options.ExecPath.Value }
func (o *Options) KernelPath() string             { return o.Options.KernelPath.Value }
func (o *Options) RootFSPath() string             { return o.Options.RootFSPath.Value }
func (o *Options) ResolvedDNS() []string          { return o.Options.ResolvedDNS }
func (o *Options) Policy() kernel.UserGroupPolicy { return o.Options.Policy }
func (o *Options) VMMUID() uint                   { return o.Options.VMMUID }
func (o *Options) VMMGID() uint                   { return o.Options.VMMGID }
func (o *Options) ImageMap() string               { return o.Options.ImageMap }
func (o *Options) ExecLin() string                { return o.Options.ExecLin }
func (o *Options) MemMiB() int                    { return o.Options.MemMiB }
func (o *Options) VCPUs() int                     { return o.Options.VCPUs }
