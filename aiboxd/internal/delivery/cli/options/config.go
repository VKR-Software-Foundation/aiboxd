package options

import (
	"flag"
	"strings"

	"aiboxd/internal/shared/config"
)

// This file is the daemon's BINDING onto internal/shared/config: which key each flag is,
// what type a file value must have, and which variables the environment rung
// carries.
//
// The order the sources are applied in is NOT here. It is config.Sources.Resolve,
// one implementation shared by every command, because a second copy of
// "flag > environment > file > default" is a second precedence rule that can
// drift. This file only says WHAT the sources apply to.

// configFlagAlias and configEnvAlias keep the daemon's spellings, which the help
// pages and every error message use.
const (
	configFlag = config.RootFlag
	configEnv  = config.RootEnv
)

// ConfigFlagName is the root's -config flag name, for a verb that registers or
// reports it.
func ConfigFlagName() string { return configFlag }

// ConfigEnvName is the environment variable the configuration chain does NOT
// fall back to, named so a refusal can say which one it did not read.
func ConfigEnvName() string { return configEnv }

// AuthTokenFlagName is the -auth-token flag name, for the redaction rule.
func AuthTokenFlagName() string { return authTokenFlag }

// JSONFlagName is the -json verb flag name. It is declared here rather than in
// each verb because several verbs and several pages print it.
const JSONFlagName = "json"

// RootConfig is the root's own values, kept apart from options so a command that
// configures no adapters (`version`) and one that only reads (`status`) still know
// where the file came from and where a `run` would log.
type RootConfig struct {
	configPath string
	logFile    string
}

// ConfigPath is the resolved -config path, or "".
func (r RootConfig) ConfigPath() string { return r.configPath }

// LogFile is the configured [log] file, or "".
func (r RootConfig) LogFile() string { return r.logFile }

// asRoot is this struct as the loader's value.
func (r RootConfig) asRoot() config.Root {
	return config.Root{Path: r.configPath, LogFile: r.logFile}
}

// rootOf is the loader's value as this struct.
func rootOf(r config.Root) RootConfig {
	return RootConfig{configPath: r.Path, logFile: r.LogFile}
}

// configKeys is every top-level key a config file may carry: one per flag of the
// `run` set, same name, same spelling, so `chroot-base = "..."` is
// `-chroot-base`. TestConfigCoversExactlyTheFlags compares this with the flag set;
// a flag added without a key (or the reverse) fails a test rather than becoming an
// undocumented half-feature.
var configKeys = map[string]bool{
	"assets-dir":          true,
	"auth-token":          true,
	"backend":             true,
	"cache-dir":           true,
	"chroot-base":         true,
	"dns":                 true,
	"exec":                true,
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
	"vcpus":               true,
	"vmm-gid":             true,
	"vmm-no-file":         true,
	"vmm-no-file-ceiling": true,
	"vmm-uid":             true,
}

// configTables is every table a config file may carry. It is a map of key sets so
// "is this table known" and "does it take this key" are answered by one value.
var configTables = map[string]map[string]bool{
	config.LogTable: {config.LogFileKey: true},
}

// configEnvFlags pairs each flag the environment can fill with the variable that
// fills it. It is stated rather than derived from the flag's name so a setting
// with no variable simply does not appear, and it is the one list the chain's
// second pass uses to hide a variable whose flag the command line already set.
//
// -dns and -auth-token are here because they have documented variables; -http is
// here because the CLIENT verbs address the daemon from the shell a prompt is
// typed into.
var configEnvFlags = map[string]string{
	httpFlag:      httpEnv,
	authTokenFlag: authTokenEnv,
	gidPolicyFlag: gidPolicyEnv,
	dnsFlag:       dnsEnv,
}

// ConfigKeys is the closed set of top-level keys a config file may carry, for a
// test that asserts the loader refused one it does not know.
func ConfigKeys() map[string]bool {
	out := make(map[string]bool, len(configKeys))
	for k := range configKeys {
		out[k] = true
	}
	return out
}

// ConfigTables is the closed set of tables a config file may carry, with each
// table's own allowed keys.
func ConfigTables() map[string]map[string]bool { return configTables }

// configSchema is configKeys and configTables as the closed set the loader
// enforces, plus the rule that decides how each file value is delivered.
//
// The KIND is not declared here. It is the flag's own value type, exactly as the
// pre-split applyKey decided it: a *dnsValue takes a list, a *GIDPolicyValue takes a
// string, and everything else is an integer or a string according to its declared
// zero value. A second type table would be a second list that drifts from the flags.
func configSchema() config.Schema {
	s := config.Schema{
		Keys:   make(map[string]config.Binding, len(configKeys)),
		Tables: configTables,
	}
	for key := range configKeys {
		s.Keys[key] = config.Binding{Key: key, Rule: deliverFileValue}
	}
	return s
}

// envLookup is an environment lookup, so a test states which rung it is on rather
// than inheriting the runner's environment.
type EnvLookup = config.EnvLookup

// resolveConfig is the whole chain for the `run`/`serve` configuration.
//
// rootArgs is the ROOT's argv (`-config <path>`); flags is the subcommand's argv.
// Both are parsed here and nowhere else, which is what makes "flags win" true even
// for a key the file also carried.
func ResolveConfig(rootArgs, flags []string, env EnvLookup) (*Options, RootConfig, error) {
	o, root, _, err := ResolveConfigWith(rootArgs, flags, env, nil, nil)
	return o, root, err
}

// resolveConfigWith is resolveConfig plus a command's OWN flags, registered on the
// same set after the daemon's and before the config file is applied.
//
// It exists because a command's flags and the configuration chain must land on ONE
// flag set: a -json parsed anywhere else is a write to a set nobody reads. The
// registration is given the set, so the caller binds its own variables there and
// reads them from the same struct afterwards.
//
// shadow is the names the caller is about to register for itself. The daemon's
// registration SKIPS them, because create's -image and run's -image are two
// settings with two defaults and binding both on one set panics. Skipping is the
// honest form of overruling: the daemon's value is unreachable on this path rather
// than quietly winning, and the caller's own default is what an unwritten flag gets.
func ResolveConfigWith(rootArgs, flags []string, env EnvLookup, shadow []string,
	extra func(*flag.FlagSet) *SandboxVerbFlags) (*Options, RootConfig, *SandboxVerbFlags, error) {
	var o *Options
	var aux *SandboxVerbFlags
	src := config.Sources{
		RootArgs: rootArgs,
		Args:     flags,
		Env:      env,
		Schema:   configSchema(),
		Flags: func(fs *flag.FlagSet) {
			o = RegisterFlagsExcept(fs, shadow)
			if extra != nil {
				aux = extra(fs)
			}
		},
		Environment: applyEnvironment,
		EnvFlags:    configEnvFlags,
		After: func(*flag.FlagSet) error {
			// The asset root's DEFAULTS are resolved here, once, after the whole
			// chain has been applied: the four asset flags have no registration-time
			// default because a -assets-dir from the config file or the environment
			// has to be visible first. A path the operator supplied is left alone;
			// only the untouched default is rewritten (assetroot.go).
			if err := o.ResolveDefaultAssets(); err != nil {
				return err
			}
			// The resolved value is validated HERE, once, so every command sees a
			// consistent configuration: `status` on a `backend = "nope"` file must
			// say so rather than report `backend:  nope` as if it were a working
			// mode. It is a pure policy check (no filesystem), so it costs nothing
			// and cannot surprise a read-only command. The error never contains the
			// token: it is built from the backend string alone.
			return o.Validate()
		},
	}
	root, err := src.Resolve()
	if err != nil {
		return nil, rootOf(root), aux, err
	}
	return o, rootOf(root), aux, nil
}

// resolveConfigFile validates ONE config file and nothing else, for `aiboxd
// config`.
//
// It is the same strict path `run` walks on the file alone — Read, Apply,
// resolveDefaultAssets, validate, then the [log] file rule — with the environment
// and the flags LEFT OUT: no AIBOXD_* is applied and no run flag is parsed, so the
// report describes the file rather than this shell. It reads the config file and,
// for a relative -assets-dir, the working directory, exactly as `run` does; it
// stats no asset, opens no log and touches no token file.
//
// Every failure carries the config path: a parse/apply error already names its line,
// a policy error from validate is wrapped with the path, and a relative [log] file
// is wrapped with the line the table was declared on.
func ResolveConfigFile(path string) (*Options, RootConfig, *config.Doc, error) {
	fs := NewFlagSet()
	o := RegisterFlagsExcept(fs, nil)

	doc, err := config.Read(path)
	if err != nil {
		return nil, RootConfig{}, nil, err
	}
	logFile, err := config.Apply(doc, configSchema(), fs)
	if err != nil {
		return nil, RootConfig{}, nil, err
	}
	if err := o.ResolveDefaultAssets(); err != nil {
		return nil, RootConfig{}, nil, err
	}
	// Validate() has no line to point at, so its error is wrapped with the path
	// only: the message already names the setting it refused.
	if err := o.Validate(); err != nil {
		return nil, RootConfig{}, nil, &config.Error{Path: path, Msg: err.Error()}
	}
	// The [log] rule needs the line, which Read recorded, so a relative log path is
	// refused at the table rather than as a bare sentence.
	if err := config.ValidateLogFile(logFile); err != nil {
		return nil, RootConfig{}, nil, &config.Error{
			Path: path,
			Line: doc.Lines[config.TableKey(config.LogTable, config.LogFileKey)],
			Msg:  err.Error(),
		}
	}
	return o, RootConfig{configPath: path, logFile: logFile}, doc, nil
}

// parseRootFlag consumes the root's argv: -config only, and nothing else.
func ParseRootFlag(args []string) (RootConfig, error) {
	root, err := config.ParseRootFlag(args)
	if err != nil {
		return RootConfig{}, err
	}
	return rootOf(root), nil
}

// applyEnvironment overwrites the file's values with AIBOXD_*, and records that it
// did.
//
// Only the settings that have a documented variable are read. Everything else is a
// flag and a config key; adding a variable for, say, -kernel would be a fourth way
// to say the same thing with no rule about which wins.
//
// AIBOXD_HTTP is here because the CLIENT verbs (`aiboxd create`, `list`, `exec`,
// ...) address the daemon from the shell a prompt is typed into, and a shell
// variable is the only source that does not need a file on disk. It is the same
// chain `status` reads: flag, then variable, then config `http`.
//
// It runs TWICE (over the file, then after the flags with flags hidden), so "unset
// or blank leaves the value in place" holds at both points.
func applyEnvironment(fs *flag.FlagSet, env EnvLookup) {
	if v, ok := env(httpEnv); ok && strings.TrimSpace(v) != "" {
		fs.Lookup(httpFlag).Value.(*inputValue).set(v, sourceEnv)
	}
	if v, ok := env(authTokenEnv); ok && strings.TrimSpace(v) != "" {
		fs.Lookup(authTokenFlag).Value.(*inputValue).set(v, sourceEnv)
	}
	if v, ok := env(gidPolicyEnv); ok && strings.TrimSpace(v) != "" {
		fs.Lookup(gidPolicyFlag).Value.(*GIDPolicyValue).set(v, sourceEnv)
	}
	if v, ok := env(dnsEnv); ok && strings.TrimSpace(v) != "" {
		fs.Lookup(dnsFlag).Value.(*dnsValue).carriedList([]string{v}, sourceEnv)
	}
}
