package model

import (
	"fmt"

	"aiboxd/internal/shared/config"
	"aiboxd/internal/shared/kernel"
)

// Backend selectors.
const (
	BackendFake = kernel.BackendFake
	BackendReal = kernel.BackendReal
)

// Demo defaults.
const (
	DemoNetNSDir            = "/var/run/netns"
	DemoRunUID              = 1000
	DemoRunGID              = 1000
	DefaultVMMNoFileCeiling = 1048576
)

// FirewallBackendDefault is the -firewall-backend default: probe the host. It is
// spelled here rather than imported from the firewall slice because the options
// layer names no outbound adapter, and the value is part of the file format
// (firewall.BackendAuto is the same string; TestFirewallBackendNamesAgree pins it).
const FirewallBackendDefault = "auto"

// Exit codes, identical to host/assets'.
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
)

// Flag and environment variable names.
const (
	ConfigFlag    = config.RootFlag
	ConfigEnv     = config.RootEnv
	AuthTokenEnv  = "AIBOXD_AUTH_TOKEN"
	AuthTokenFlag = "auth-token"
	TokenFileEnv  = "AIBOXD_TOKEN_FILE"
	TokenFileFlag = "token-file"
	HTTPFlag      = "http"
	HTTPEnv       = "AIBOXD_HTTP"
	GIDPolicyEnv  = "AIBOXD_GID_POLICY"
	GIDPolicyFlag = "gid-policy"
	DNSFlag       = "dns"
	DNSEnv        = "AIBOXD_DNS"
	AssetsDirFlag = "assets-dir"
)

// GIDPolicyEnvName is the environment variable consulted when -gid-policy was not passed explicitly.
func GIDPolicyEnvName() string { return GIDPolicyEnv }

// ErrUsage marks an error that is the COMMAND LINE's fault.
var ErrUsage = config.UsageError

// UsageErr wraps err so ExitFor reports it as a usage failure.
func UsageErr(err error) error { return fmt.Errorf("%w: %w", ErrUsage, err) }

// Source is where a resolved value came from.
type Source = config.Source

const (
	SourceDefault = config.SourceDefault
	SourceConfig  = config.SourceConfig
	SourceEnv     = config.SourceEnv
	SourceFlag    = config.SourceFlag
)

// Carried is implemented by every flag.Value whose source has to be remembered.
type Carried = config.Carried

// Provided records provenance with the precedence as its ordering.
type Provided struct{ From Source }

func (p *Provided) take(s Source) {
	if s >= p.From {
		p.From = s
	}
}

// Options is every flag this command reads, in one struct so the composition
// root can be tested without parsing os.Args.
type Options struct {
	Backend string

	Image   string
	ExecLin string
	MemMiB  int
	VCPUs   int

	JailerPath InputValue
	ExecPath   InputValue
	ChrootBase string
	NetNSDir   string
	// FirewallBackend is the firewall frontend to drive: "iptables", "nft", or
	// "auto" to probe the host. Empty resolves to "auto".
	FirewallBackend string
	CacheDir        string
	KernelPath      InputValue
	RootFSPath      InputValue
	AssetsDir       InputValue
	AssetsRoot      string

	VMMUID uint
	VMMGID uint

	AuthToken InputValue
	TokenFile InputValue
	GIDPolicy GIDPolicyValue
	DNS       DNSValue

	ImageMap string
	HTTPAddr InputValue

	MaxSandboxes     int
	VMMNoFile        int
	VMMNoFileCeiling int

	Policy      kernel.UserGroupPolicy
	ResolvedDNS []string
}
