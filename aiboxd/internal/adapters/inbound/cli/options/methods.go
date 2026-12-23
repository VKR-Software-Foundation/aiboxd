package options

import (
	"flag"
	"io"
	"os"

	"aiboxd/internal/adapters/inbound/cli/options/adapters"
	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/auth"
	"aiboxd/internal/adapters/inbound/cli/options/config"
	"aiboxd/internal/adapters/inbound/cli/options/dns"
	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/help"
	"aiboxd/internal/adapters/inbound/cli/options/jailer"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// Adapter translation.

func (o *Options) NewVMIDs() VMIDs {
	return VMIDs{uid: uint32(o.Options.VMMUID), gid: uint32(o.Options.VMMGID)}
}

func (o *Options) FirecrackerConfig(ids VMIDs, hostHard uint64) firecracker.Config {
	return adapters.FirecrackerConfig(&o.Options, ids.uid, ids.gid, hostHard)
}

func (o *Options) NetworkConfig(ids VMIDs) network.Config {
	return adapters.NetworkConfig(&o.Options, ids.uid, ids.gid)
}

func ArtifactsConfig(o *Options, policy kernel.UserGroupPolicy, resolvers []string) artifacts.Config {
	return adapters.ArtifactsConfig(&o.Options, policy, resolvers)
}

func (o *Options) Summarize(ids VMIDs, dnsList []string, authSummary string) string {
	return adapters.Summarize(&o.Options, ids.uid, ids.gid, dnsList, authSummary)
}

// Assets and capacity.

func (o *Options) CapacityOf() (sandbox.MaxSandboxes, error) {
	return assets.CapacityOf(&o.Options)
}

func (o *Options) RealAssets() error { return assets.RealAssets(&o.Options) }

func (o *Options) RealAssetProblems() []error { return assets.RealAssetProblems(&o.Options) }

func EnsureNetNSDir(dir string, mkdir func(string, os.FileMode) error) error {
	return assets.EnsureNetNSDir(dir, mkdir)
}

func RealFlagSet(args ...string) *Options {
	o := flags.RealFlagSet(args...)
	if o == nil {
		return nil
	}
	return &Options{Options: *o}
}

func (o *Options) ResolveDefaultAssets() error {
	return assets.ResolveDefaultAssets(&o.Options)
}

func (o *Options) AssetsRootForReport() string {
	return assets.AssetsRootForReport(&o.Options)
}

func AssetsDirFlagName() string  { return assets.AssetsDirFlagName() }
func InstalledAssetsDir() string { return assets.InstalledAssetsDir() }
func DefaultAssetsDir() string   { return assets.DefaultAssetsDir() }
func DefaultTokenPath() string   { return assets.DefaultTokenPath() }

// Auth and tokens.

func (o *Options) ResolveGIDPolicy() (kernel.UserGroupPolicy, error) {
	return auth.ResolveGIDPolicy(&o.Options)
}

func AuthTokenEnvName() string { return auth.AuthTokenEnvName() }

func (o *Options) ResolveAuthToken() (string, error) {
	return auth.ResolveAuthToken(&o.Options)
}

func (o *Options) ResolveAuthTokenOnlyForAPI(serveAPI bool) error {
	return auth.ResolveAuthTokenOnlyForAPI(&o.Options, serveAPI)
}

func (o *Options) Validate() error { return auth.Validate(&o.Options) }

func (o *Options) SelectedToken() (TokenSource, string) {
	return auth.SelectedToken(&o.Options)
}

func (o *Options) TokenPath() string { return auth.TokenPath(&o.Options) }

func TokenFileFlagName() string { return model.TokenFileFlag }
func TokenFileEnvName() string  { return model.TokenFileEnv }

func (o *Options) ResolveStartupToken() (string, TokenSource, error) {
	return auth.ResolveStartupToken(&o.Options)
}

func (o *Options) PersistSuppliedToken(tok string) error {
	return auth.PersistSuppliedToken(&o.Options, tok)
}

func (o *Options) ResolveObservedToken() (TokenSource, TokenFileState) {
	return auth.ResolveObservedToken(&o.Options)
}

func (o *Options) AuthSummary(token string, src TokenSource) string {
	return auth.AuthSummary(&o.Options, token, src)
}

// DNS.

func DNSFlagName() string { return dns.DNSFlagName() }
func DNSEnvName() string  { return dns.DNSEnvName() }

func (o *Options) DNSServerList(resolvConfPath, fallbackPath string) ([]string, error) {
	return dns.DNSServerList(&o.Options, resolvConfPath, fallbackPath)
}

func RegisterDNSFlag(fs *flag.FlagSet, target *dnsValue) {
	dns.RegisterDNSFlag(fs, target)
}

// Flag registration.

func RegisterFlags(fs *flag.FlagSet) *Options {
	o := &Options{}
	flags.RegisterFlagsInto(fs, &o.Options)
	return o
}

func RegisterFlagsExcept(fs *flag.FlagSet, skip []string) *Options {
	o := &Options{}
	flags.RegisterFlagsExceptInto(fs, &o.Options, skip)
	return o
}

func RegisterSandboxGroupFlags(fs *flag.FlagSet) *Options {
	o := &Options{}
	flags.RegisterSandboxGroupFlagsInto(fs, &o.Options)
	return o
}

func RegisterSandboxAssetFlags(fs *flag.FlagSet, o *Options) {
	flags.RegisterSandboxAssetFlags(fs, &o.Options)
}

func RegisterDaemonFlags(fs *flag.FlagSet, o *Options) {
	flags.RegisterDaemonFlags(fs, &o.Options)
}

func RegisterGIDPolicyFlag(fs *flag.FlagSet, target *GIDPolicyValue) {
	flags.RegisterGIDPolicyFlag(fs, target)
}

func RegisterConnectionFlagsInto(fs *flag.FlagSet) {
	flags.RegisterConnectionFlagsInto(fs)
}

func HTTPFlagName() string { return flags.HTTPFlagName() }
func HTTPEnvName() string  { return flags.HTTPEnvName() }

func RegisterDemoFlags(fs *flag.FlagSet, o *Options) {
	flags.RegisterDemoFlags(fs, &o.Options)
}

func RegisterDemoFlagsExcept(fs *flag.FlagSet, o *Options, skip []string) {
	flags.RegisterDemoFlagsExcept(fs, &o.Options, skip)
}

func NewFlagSet() *flag.FlagSet { return flags.NewFlagSet() }

func NewFlagSetOptions() *Options {
	o := flags.NewFlagSetOptions()
	if o == nil {
		return nil
	}
	return &Options{Options: *o}
}

// Argv helpers.

func DropConfigFlag(args []string) []string { return flags.DropConfigFlag(args) }

func SplitRootConfig(args []string) (root, rest []string) {
	return flags.SplitRootConfig(args)
}

func SplitRootArgs(args []string) (root, rest []string) { return flags.SplitRootArgs(args) }

func SplitExecArgsWithFlags(args []string, verb string, fs *flag.FlagSet, label, usage string) (name string, argv []string, head []string, err error) {
	return flags.SplitExecArgsWithFlags(args, verb, fs, label, usage)
}

func LastPositionalWith(fs *flag.FlagSet, head []string) (name string, rest []string, err error) {
	return flags.LastPositionalWith(fs, head)
}

func WantsHelp(args []string) bool { return flags.WantsHelp(args) }

func IsBoolFlag(fs *flag.FlagSet, name string) bool { return flags.IsBoolFlag(fs, name) }

func SplitNameArg(args []string, fs *flag.FlagSet) (names, rest []string) {
	return flags.SplitNameArg(args, fs)
}

// Configuration chain.

func ConfigFlagName() string      { return config.ConfigFlagName() }
func ConfigEnvName() string       { return config.ConfigEnvName() }
func AuthTokenFlagName() string   { return config.AuthTokenFlagName() }
func ConfigKeys() map[string]bool { return config.ConfigKeys() }

func InstalledConfigPath() string { return config.InstalledConfigPath() }
func DefaultConfigPath() string   { return config.DefaultConfigPath() }

func ApplyDefaultConfig(rootArgs []string, defaultPath string) []string {
	return config.ApplyDefaultConfig(rootArgs, defaultPath)
}

func ConfigTables() map[string]map[string]bool { return config.ConfigTables() }

func ResolveConfig(rootArgs, flagsArg []string, env EnvLookup) (*Options, RootConfig, error) {
	o, root, err := config.ResolveConfig(rootArgs, flagsArg, env)
	if o == nil {
		return nil, root, err
	}
	return &Options{Options: *o}, root, err
}

func ResolveConfigWith(rootArgs, flagsArg []string, env EnvLookup, shadow []string, extra func(*flag.FlagSet) *SandboxVerbFlags) (*Options, RootConfig, *SandboxVerbFlags, error) {
	o, root, aux, err := config.ResolveConfigWith(rootArgs, flagsArg, env, shadow, extra)
	if o == nil {
		return nil, root, aux, err
	}
	return &Options{Options: *o}, root, aux, err
}

func ResolveConfigFile(path string) (*Options, RootConfig, *Doc, error) {
	o, root, doc, err := config.ResolveConfigFile(path)
	if o == nil {
		return nil, root, doc, err
	}
	return &Options{Options: *o}, root, doc, err
}

// ResolveConfigBody validates a candidate config body already in memory, opening
// no file. Same checks as ResolveConfigFile; the path only labels errors.
func ResolveConfigBody(path string, body []byte) (*Options, RootConfig, *Doc, error) {
	o, root, doc, err := config.ResolveConfigBody(path, body)
	if o == nil {
		return nil, root, doc, err
	}
	return &Options{Options: *o}, root, doc, err
}

func ParseRootFlag(args []string) (RootConfig, error) { return config.ParseRootFlag(args) }

func OpenLog(path string, fallback io.Writer) (io.Writer, func() error, error) {
	return config.OpenLog(path, fallback)
}

func WriteJSON(w io.Writer, v any) error { return config.WriteJSON(w, v) }

// Help pages.

func ManualPage(sections ...Section) string { return help.ManualPage(sections...) }

func ExitStatusLines() []string { return help.ExitStatusLines() }

func RequiredFlagNames(name string) bool { return help.RequiredFlagNames(name) }

func CommandPage(cmd, description string, fs *flag.FlagSet, extra, tail []Section) string {
	return help.CommandPage(cmd, description, fs, extra, tail)
}

func ClientCommandPage(cmd, description string, fs *flag.FlagSet, extra, tail []Section) string {
	return help.ClientCommandPage(cmd, description, fs, extra, tail)
}

func PlainCommandPage(cmd, description string, fs *flag.FlagSet, examples []string) string {
	return help.PlainCommandPage(cmd, description, fs, examples)
}

func CommandExamples(cmd string) []string     { return help.CommandExamples(cmd) }
func CommandExamplesPage(cmd string) []string { return help.CommandExamplesPage(cmd) }
func DNSSection() Section                     { return help.DNSSection() }
func RealBackendSection() Section             { return help.RealBackendSection() }
func RootFlagSet() *flag.FlagSet              { return help.RootFlagSet() }
func RunFlagSet() *flag.FlagSet               { return help.RunFlagSet() }
func UsageText() string                       { return help.UsageText() }
func RootHelp() string                        { return help.RootHelp() }

func RootHelpWithTable(table func() (names, descs []string)) string {
	return help.RootHelpWithTable(table)
}

func SetRootHelpTable(table func() (names, descs []string)) {
	help.SetRootHelpTable(table)
}

func RenderRootHelp(root, runSet *flag.FlagSet, table func() (names, descs []string)) string {
	return help.RenderRootHelp(root, runSet, table)
}

func RunUsage() string  { return help.RunUsage() }
func HelpUsage() string { return help.HelpUsage() }

// Usage and exit discipline.

func UsageError(stderr io.Writer, what, why string) int {
	return help.UsageError(stderr, what, why)
}

func UsageErr(err error) error { return model.UsageErr(err) }

func ExitFor(stderr io.Writer, err error) int { return flags.ExitFor(stderr, err) }
func Fail(stderr io.Writer, err error) int    { return flags.Fail(stderr, err) }

func FlagDefault(name string) string            { return flags.FlagDefault(name) }
func FlagList() []*flag.Flag                    { return flags.FlagList() }
func CheckDescription(name, desc string) string { return flags.CheckDescription(name, desc) }

func GIDPolicyEnvName() string { return model.GIDPolicyEnvName() }

// Jailer budget.

func JailerNoFile(configured, ceiling, hostHard uint64) uint64 {
	return jailer.JailerNoFile(configured, ceiling, hostHard)
}

func CheckJailerNoFile(jailerLimit, hostHard uint64, jailerFlag, ceilingFlag string) error {
	return jailer.CheckJailerNoFile(jailerLimit, hostHard, jailerFlag, ceilingFlag)
}
