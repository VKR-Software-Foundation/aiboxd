package config

import (
	"bytes"
	"flag"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/auth"
	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	sharedconfig "aiboxd/internal/shared/config"
)

const (
	configFlag = model.ConfigFlag
	configEnv  = model.ConfigEnv
)

// ConfigFlagName is the root's -config flag name.
func ConfigFlagName() string { return configFlag }

// ConfigEnvName is the environment variable the configuration chain does NOT fall back to.
func ConfigEnvName() string { return configEnv }

// AuthTokenFlagName is the -auth-token flag name, for the redaction rule.
func AuthTokenFlagName() string { return model.AuthTokenFlag }

// JSONFlagName is the -json verb flag name.
const JSONFlagName = "json"

// RootConfig is the root's own values, kept apart from options.
type RootConfig struct {
	configPath string
	logFile    string
}

// ConfigPath is the resolved -config path, or "".
func (r RootConfig) ConfigPath() string { return r.configPath }

// LogFile is the configured [log] file, or "".
func (r RootConfig) LogFile() string { return r.logFile }

func (r RootConfig) asRoot() sharedconfig.Root {
	return sharedconfig.Root{Path: r.configPath, LogFile: r.logFile}
}

func rootOf(r sharedconfig.Root) RootConfig {
	return RootConfig{configPath: r.Path, logFile: r.LogFile}
}

var configKeys = map[string]bool{
	"assets-dir":          true,
	"auth-token":          true,
	"backend":             true,
	"cache-dir":           true,
	"chroot-base":         true,
	"dns":                 true,
	"exec":                true,
	"firewall-backend":    true,
	"firecracker":         true,
	"gid-policy":          true,
	"http":                true,
	"image":               true,
	"image-map":           true,
	"jailer":              true,
	"kernel":              true,
	"max-sandboxes":       true,
	"mem":                 true,
	"netns-dir":           true,
	"rootfs":              true,
	"token-file":          true,
	"vcpus":               true,
	"vmm-gid":             true,
	"vmm-no-file":         true,
	"vmm-no-file-ceiling": true,
	"vmm-uid":             true,
}

var configTables = map[string]map[string]bool{
	sharedconfig.LogTable: {sharedconfig.LogFileKey: true},
}

var configEnvFlags = map[string]string{
	model.HTTPFlag:      model.HTTPEnv,
	model.AuthTokenFlag: model.AuthTokenEnv,
	model.TokenFileFlag: model.TokenFileEnv,
	model.GIDPolicyFlag: model.GIDPolicyEnv,
	model.DNSFlag:       model.DNSEnv,
}

// ConfigKeys is the closed set of top-level keys a config file may carry.
func ConfigKeys() map[string]bool {
	out := make(map[string]bool, len(configKeys))
	for k := range configKeys {
		out[k] = true
	}
	return out
}

// ConfigTables is the closed set of tables a config file may carry.
func ConfigTables() map[string]map[string]bool { return copyConfigTables() }

func copyConfigTables() map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(configTables))
	for table, keys := range configTables {
		cp := make(map[string]bool, len(keys))
		for k := range keys {
			cp[k] = true
		}
		out[table] = cp
	}
	return out
}

func configSchema() sharedconfig.Schema {
	s := sharedconfig.Schema{
		Keys:   make(map[string]sharedconfig.Binding, len(configKeys)),
		Tables: copyConfigTables(),
	}
	for key := range configKeys {
		s.Keys[key] = sharedconfig.Binding{Key: key, Rule: deliverFileValue}
	}
	return s
}

// EnvLookup is an environment lookup.
type EnvLookup = sharedconfig.EnvLookup

// ResolveConfig is the whole chain for the `run`/`serve` configuration.
func ResolveConfig(rootArgs, argv []string, env EnvLookup) (*model.Options, RootConfig, error) {
	o, root, _, err := ResolveConfigWith(rootArgs, argv, env, nil, nil)
	return o, root, err
}

// ResolveConfigWith is ResolveConfig plus a command's OWN flags.
func ResolveConfigWith(rootArgs, argv []string, env EnvLookup, shadow []string,
	extra func(*flag.FlagSet) *flags.SandboxVerbFlags) (*model.Options, RootConfig, *flags.SandboxVerbFlags, error) {
	var o *model.Options
	var aux *flags.SandboxVerbFlags
	src := sharedconfig.Sources{
		RootArgs: rootArgs,
		Args:     argv,
		Env:      env,
		Schema:   configSchema(),
		Flags: func(fs *flag.FlagSet) {
			o = flags.RegisterFlagsExcept(fs, shadow)
			if extra != nil {
				aux = extra(fs)
			}
		},
		Environment: applyEnvironment,
		EnvFlags:    configEnvFlags,
		After: func(*flag.FlagSet) error {
			if err := assets.ResolveDefaultAssets(o); err != nil {
				return err
			}
			return auth.Validate(o)
		},
	}
	root, err := src.Resolve()
	if err != nil {
		return nil, rootOf(root), aux, err
	}
	return o, rootOf(root), aux, nil
}

// ResolveConfigFile validates ONE config file and nothing else.
func ResolveConfigFile(path string) (*model.Options, RootConfig, *sharedconfig.Doc, error) {
	doc, err := sharedconfig.Read(path)
	if err != nil {
		return nil, RootConfig{}, nil, err
	}
	return resolveConfigDoc(path, doc)
}

// ResolveConfigBody validates ONE candidate config body already held in memory,
// touching no filesystem at all. path is used for nothing but error messages.
//
// This is ResolveConfigFile's validation half with the open() removed: the same
// sharedconfig.Parse, the same Apply, the same checks. Callers that have the
// bytes - a config set's candidate - must use it instead of writing the body to
// a temp file, because creating that temp file needs a privilege the caller may
// not have and does not need.
func ResolveConfigBody(path string, body []byte) (*model.Options, RootConfig, *sharedconfig.Doc, error) {
	doc, err := sharedconfig.Parse(path, bytes.NewReader(body))
	if err != nil {
		return nil, RootConfig{}, nil, err
	}
	return resolveConfigDoc(path, doc)
}

// resolveConfigDoc is the shared tail of both: apply the doc to a flag set, then
// run the same asset and auth checks.
func resolveConfigDoc(path string, doc *sharedconfig.Doc) (*model.Options, RootConfig, *sharedconfig.Doc, error) {
	fs := flags.NewFlagSet()
	o := flags.RegisterFlagsExcept(fs, nil)

	logFile, err := sharedconfig.Apply(doc, configSchema(), fs)
	if err != nil {
		return nil, RootConfig{}, nil, err
	}
	if err := assets.ResolveDefaultAssets(o); err != nil {
		return nil, RootConfig{}, nil, err
	}
	if err := auth.Validate(o); err != nil {
		return nil, RootConfig{}, nil, &sharedconfig.Error{Path: path, Msg: err.Error()}
	}
	if err := sharedconfig.ValidateLogFile(logFile); err != nil {
		return nil, RootConfig{}, nil, &sharedconfig.Error{
			Path: path,
			Line: doc.Lines[sharedconfig.TableKey(sharedconfig.LogTable, sharedconfig.LogFileKey)],
			Msg:  err.Error(),
		}
	}
	return o, RootConfig{configPath: path, logFile: logFile}, doc, nil
}

// ParseRootFlag consumes the root's argv: -config only, and nothing else.
func ParseRootFlag(args []string) (RootConfig, error) {
	root, err := sharedconfig.ParseRootFlag(args)
	if err != nil {
		return RootConfig{}, err
	}
	return rootOf(root), nil
}

func applyEnvironment(fs *flag.FlagSet, env EnvLookup) {
	if v, ok := env(model.HTTPEnv); ok && strings.TrimSpace(v) != "" {
		model.SetInputValue(fs.Lookup(model.HTTPFlag).Value.(*model.InputValue), v, model.SourceEnv)
	}
	if v, ok := env(model.AuthTokenEnv); ok && strings.TrimSpace(v) != "" {
		model.SetInputValue(fs.Lookup(model.AuthTokenFlag).Value.(*model.InputValue), v, model.SourceEnv)
	}
	if v, ok := env(model.TokenFileEnv); ok && strings.TrimSpace(v) != "" {
		model.SetInputValue(fs.Lookup(model.TokenFileFlag).Value.(*model.InputValue), v, model.SourceEnv)
	}
	if v, ok := env(model.GIDPolicyEnv); ok && strings.TrimSpace(v) != "" {
		model.SetGIDPolicy(fs.Lookup(model.GIDPolicyFlag).Value.(*model.GIDPolicyValue), v, model.SourceEnv)
	}
	if v, ok := env(model.DNSEnv); ok && strings.TrimSpace(v) != "" {
		model.CarryDNSList(fs.Lookup(model.DNSFlag).Value.(*model.DNSValue), []string{v}, model.SourceEnv)
	}
}
