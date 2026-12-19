package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// This file is the ONE resolver behind every configuration value the daemon has.
//
// THE PRECEDENCE, and it is the whole point of the file:
//
//	flag  >  environment (AIBOXD_*)  >  -config file  >  the flag's default
//
// It is implemented by applying the sources in REVERSE — lowest first — and
// letting each higher source overwrite: the flag set is born with its defaults,
// the config file is written onto it, the environment over that, and the flags are
// parsed LAST, so a flag argument simply overwrites whatever is below it. Nothing
// here asks "which source won?"; the order of application IS the answer, so there
// is no second precedence rule to drift.
//
// The shape this replaces had one resolver per setting (resolveAuthToken,
// resolveGIDPolicy, dnsServerList), each with its own flag.Visit and its own idea
// of "was it set". A THIRD source in that shape means a third "was it set" in each
// resolver and a fourth place to forget it. Here there is one tracking type,
// source, that each value-carrying flag records, and the resolvers are readers of
// that one answer.

// configFlag is the root flag: `aiboxd -config <path> <command>`.
//
// It is deliberately NOT on the run flag set and it deliberately has NO
// environment fallback. A config path in AIBOXD_CONFIG would be a configuration
// source invisible in `ps` and in the unit file at once, so two `aiboxd run`
// processes under different environments could read different files.
const configFlag = "config"

// configEnv names a variable this program must NEVER consult. It exists so a test
// can assert its absence: the negative witness for the rule above.
const configEnv = "AIBOXD_CONFIG"

// rootConfig is the root's own values, kept apart from options so a command that
// configures no adapters (`version`) and one that only reads (`status`) still know
// where the file came from and where a `run` would log.
type rootConfig struct {
	configPath string
	logFile    string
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
	"log": {logFileName: true},
}

// envLookup is an environment lookup, so a test states which rung it is on rather
// than inheriting the runner's environment.
type envLookup func(string) (string, bool)

// resolveConfig is the whole chain for the `run`/`serve` configuration.
//
// rootArgs is the ROOT's argv (`-config <path>`); flags is the subcommand's argv.
// Both are parsed here and nowhere else, which is what makes "flags win" true even
// for a key the file also carried.
func resolveConfig(rootArgs, flags []string, env envLookup) (*options, rootConfig, error) {
	o, root, _, err := resolveConfigWith(rootArgs, flags, env, nil, nil)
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
// honest form of overruling: the daemon's value is unreachable on this path
// rather than quietly winning, and the caller's own default is what an unwritten
// flag gets.
func resolveConfigWith(rootArgs, flags []string, env envLookup, shadow []string,
	extra func(*flag.FlagSet) *sandboxVerbFlags) (*options, rootConfig, *sandboxVerbFlags, error) {
	if env == nil {
		env = os.LookupEnv
	}
	root, err := parseRootFlag(rootArgs)
	if err != nil {
		return nil, rootConfig{}, nil, err
	}

	fs := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	o := registerFlagsExcept(fs, shadow)
	var aux *sandboxVerbFlags
	if extra != nil {
		aux = extra(fs)
	}
	// Rung 3, from the bottom: the config file, written onto the defaults.
	logFile := ""
	if root.configPath != "" {
		doc, err := readConfig(root.configPath)
		if err != nil {
			return nil, root, aux, err
		}
		if logFile, err = applyConfig(doc, fs); err != nil {
			return nil, root, aux, err
		}
	}

	// Rung 2: the environment, over the file. A variable that is unset (or
	// blank) leaves the file's value in place, because "set but empty" is not a
	// value anybody meant to deploy.
	applyEnvironment(o, env)

	// Rung 1, from the top: the flags. Parsed LAST, so each overrides both.
	if err := fs.Parse(flags); err != nil {
		return nil, root, aux, usageErr(err)
	}
	if fs.NArg() > 0 {
		return nil, root, aux, usageErr(fmt.Errorf("unexpected argument %q; flags come after the "+
			"command and nothing comes after them", fs.Arg(0)))
	}

	// The flags have just overwritten the values, so the environment's
	// provenance has to be re-recorded for any key no flag addressed: the
	// resolvers ask "was this the environment's?" — a question about history,
	// not value.
	markEnvSources(o, fs, env)

	root.logFile = logFile

	// The asset root's DEFAULTS are resolved here, once, after the whole chain
	// has been applied: the four asset flags have no registration-time default
	// because a -assets-dir from the config file or the environment has to be
	// visible first. A path the operator supplied is left alone; only the
	// untouched default is rewritten (assetroot.go).
	if err := o.resolveDefaultAssets(); err != nil {
		return nil, root, aux, err
	}

	// The resolved value is validated HERE, once, so every command sees a
	// consistent configuration: `status` on a `backend = "nope"` file must say
	// so rather than report `backend:  nope` as if it were a working mode. It is
	// a pure policy check (no filesystem), so it costs nothing and cannot
	// surprise a read-only command. The error never contains the token: it is
	// built from the backend string alone.
	if err := o.validate(); err != nil {
		return nil, root, aux, err
	}
	return o, root, aux, nil
}

// resolveConfigFile validates ONE config file and nothing else, for `aiboxd
// config`.
//
// It is the same strict path `run` walks on the file alone — readConfig, applyConfig,
// resolveDefaultAssets, validate, then the [log] file rule — with the environment
// and the flags LEFT OUT: no AIBOXD_* is applied and no run flag is parsed, so the
// report describes the file rather than this shell. It reads the config file and,
// for a relative -assets-dir, the working directory, exactly as `run` does; it
// stats no asset, opens no log and touches no token file.
//
// Every failure carries the config path: a parse/apply error already names its line,
// a policy error from validate is wrapped with the path, and a relative [log] file
// is wrapped with the line the table was declared on.
func resolveConfigFile(path string) (*options, rootConfig, *configDoc, error) {
	fs := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	o := registerFlagsExcept(fs, nil)

	doc, err := readConfig(path)
	if err != nil {
		return nil, rootConfig{}, nil, err
	}
	logFile, err := applyConfig(doc, fs)
	if err != nil {
		return nil, rootConfig{}, nil, err
	}
	if err := o.resolveDefaultAssets(); err != nil {
		return nil, rootConfig{}, nil, err
	}
	// validate() has no line to point at, so its error is wrapped with the path
	// only: the message already names the setting it refused.
	if err := o.validate(); err != nil {
		return nil, rootConfig{}, nil, &configError{Path: path, Msg: err.Error()}
	}
	// The [log] rule needs the line, which readConfig recorded, so a relative log
	// path is refused at the table rather than as a bare sentence.
	if err := validateLogFile(logFile); err != nil {
		return nil, rootConfig{}, nil, &configError{
			Path: path,
			Line: doc.lines[tableKey("log", logFileName)],
			Msg:  err.Error(),
		}
	}
	return o, rootConfig{configPath: path, logFile: logFile}, doc, nil
}

// parseRootFlag consumes the root's argv: -config only, and nothing else.
func parseRootFlag(args []string) (rootConfig, error) {
	rf := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	rf.SetOutput(io.Discard)
	rf.Usage = func() {}
	path := rf.String(configFlag, "", "")
	if err := rf.Parse(args); err != nil {
		return rootConfig{}, usageErr(err)
	}
	if rf.NArg() > 0 {
		return rootConfig{}, usageErr(fmt.Errorf("unknown root flag or stray argument %q; the "+
			"root's only flag is -%s, and the command follows it", rf.Arg(0), configFlag))
	}
	return rootConfig{configPath: *path}, nil
}

// applyConfig writes every key of doc onto fs and returns the [log] file.
//
// The ORDER is unknown things first, so a typo is all the operator sees, then the
// values. An unknown key is an error NAMING it: a typo in `auth-token` falls back
// to "no token", which under a service manager is "fail to start" and under a shell
// is a daemon nobody authenticated. Both are worse than a refusal to start.
func applyConfig(doc *configDoc, fs *flag.FlagSet) (string, error) {
	for table, keys := range doc.tables {
		allowed, ok := configTables[table]
		if !ok {
			return "", &configError{doc.path, doc.lines["[table]."+table],
				fmt.Sprintf("unknown table [%s]", table)}
		}
		for key := range keys {
			if !allowed[key] {
				return "", &configError{doc.path, doc.lines[tableKey(table, key)],
					fmt.Sprintf("unknown key %q in table [%s]", key, table)}
			}
		}
	}
	for _, key := range doc.topKeys() {
		if !configKeys[key] {
			return "", &configError{doc.path, doc.lines[rootKey(key)],
				fmt.Sprintf("unknown key %q; the accepted keys are the flags of `run` "+
					"(see `aiboxd run -h`)", key)}
		}
	}

	logFile := ""
	for key, value := range doc.tables["log"] {
		if key == logFileName {
			logFile = value.text()
		}
	}

	for _, key := range doc.topKeys() {
		if err := applyKey(fs, key, doc.top[key]); err != nil {
			return "", &configError{doc.path, doc.lines[rootKey(key)], err.Error()}
		}
	}
	return logFile, nil
}

// applyKey hands one value to its real flag, checking the kind against the flag's
// declared type first: `mem = "lots"` is an error WITH A LINE NUMBER here, not an
// integer parse failure three layers down with none.
func applyKey(fs *flag.FlagSet, name string, v configValue) error {
	f := fs.Lookup(name)
	if f == nil {
		// Unreachable via configKeys (a test compares the two), and still an
		// error rather than a silent skip.
		return fmt.Errorf("no flag -%s for this config key", name)
	}
	switch typed := f.Value.(type) {
	case *dnsValue:
		if v.Kind != kindArray {
			return fmt.Errorf("%s must be an array of strings, e.g. [\"203.0.113.9\"]", name)
		}
		for _, s := range v.Array {
			if err := typed.Set(s); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		// Set recorded sourceFlag; the file is what actually set it.
		typed.carried(sourceConfig)
		return nil
	case *gidPolicyValue:
		if v.Kind != kindString {
			return fmt.Errorf("%s must be a string", name)
		}
		typed.set(v.Str, sourceConfig)
		return nil
	}

	switch v.Kind {
	case kindString:
		if isIntFlag(f) {
			return fmt.Errorf("%s must be an integer, got the string %q", name, v.Str)
		}
		if err := f.Value.Set(v.Str); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case kindInt:
		if !isIntFlag(f) {
			return fmt.Errorf("%s must be a string, got the integer %d", name, v.Int)
		}
		if err := f.Value.Set(strconv.FormatInt(v.Int, 10)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case kindArray:
		return fmt.Errorf("%s does not take an array", name)
	case kindBool:
		return fmt.Errorf("%s does not take true/false; the accepted keys are the flags of `run`", name)
	}
	if tracked, ok := f.Value.(carriedValue); ok {
		tracked.carried(sourceConfig)
	}
	return nil
}

// isIntFlag reports whether f was registered as an integer, by asking its declared
// zero value. flag has no type query, and the alternative — a table of integer flag
// names — is exactly the second list that drifts.
func isIntFlag(f *flag.Flag) bool {
	v, ok := f.Value.(interface{ Get() any })
	if !ok {
		return false
	}
	switch v.Get().(type) {
	case int, int64, uint, uint64:
		return true
	}
	return false
}

// applyEnvironment overwrites the file's values with AIBOXD_*, and records that
// it did.
//
// Only the settings that have a documented variable are read. Everything else
// is a flag and a config key; adding a variable for, say, -kernel would be a
// fourth way to say the same thing with no rule about which wins.
//
// AIBOXD_HTTP is here because the CLIENT verbs (`aiboxd create`, `list`, `exec`,
// ...) address the daemon from the shell a prompt is typed into, and a shell
// variable is the only source that does not need a file on disk. It is the same
// chain `status` reads: flag, then variable, then config `http`.
func applyEnvironment(o *options, env envLookup) {
	if v, ok := env(httpEnv); ok && strings.TrimSpace(v) != "" {
		o.httpAddr.set(v, sourceEnv)
	}
	if v, ok := env(authTokenEnv); ok && strings.TrimSpace(v) != "" {
		o.authToken.set(v, sourceEnv)
	}
	if v, ok := env(gidPolicyEnv); ok && strings.TrimSpace(v) != "" {
		o.gidPolicy.set(v, sourceEnv)
	}
	if v, ok := env(dnsEnv); ok && strings.TrimSpace(v) != "" {
		o.dns.carriedList([]string{v}, sourceEnv)
	}
}

// markEnvSources re-records the environment's provenance AFTER the flags were
// parsed, for a key the environment supplied and no flag overrode.
//
// It is a second pass because the flags are parsed last and overwrite blindly: a
// single pass cannot both let the flag win and remember that the environment was
// the source. The condition is "the flag set does not report the key as SET", which
// is the same question flag.Visit answers — and the one place a comparison against
// a default would be wrong (an explicit -x="" is not the default).
func markEnvSources(o *options, fs *flag.FlagSet, env envLookup) {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	if !set[httpFlag] {
		if v, ok := env(httpEnv); ok && strings.TrimSpace(v) != "" {
			o.httpAddr.set(v, sourceEnv)
		}
	}
	if !set[authTokenFlag] {
		if v, ok := env(authTokenEnv); ok && strings.TrimSpace(v) != "" {
			o.authToken.set(v, sourceEnv)
		}
	}
	if !set[gidPolicyFlag] {
		if v, ok := env(gidPolicyEnv); ok && strings.TrimSpace(v) != "" {
			o.gidPolicy.set(v, sourceEnv)
		}
	}
	if !set[dnsFlag] {
		if v, ok := env(dnsEnv); ok && strings.TrimSpace(v) != "" {
			o.dns.carriedList([]string{v}, sourceEnv)
		}
	}
}

// --- source tracking ---------------------------------------------------------

// source is where a resolved value came from. It is recorded rather than inferred,
// because "flag > env > config > default" has to be answerable per key, and a value
// equal to a default is not evidence of anything.
type source int

const (
	sourceDefault source = iota
	sourceConfig
	sourceEnv
	sourceFlag
)

// carriedValue is implemented by every flag.Value in this package that has to
// remember its source. A plain string flag does not: its source is only ever a
// flag argument or the config file, and the config is applied before the flags are
// parsed, so the flag overwrites blindly and whatever is left is the file's.
type carriedValue interface {
	carried(source)
}

// provided records provenance with the precedence as its ordering: a later, higher
// source overwrites a lower one, and a repeated write from the same source is
// idempotent.
type provided struct{ from source }

func (p *provided) take(s source) {
	if s >= p.from {
		p.from = s
	}
}

// --- inputValue: a string flag that remembers WHAT set it --------------------

// inputValue is a string flag that remembers whether it was SET and by which
// source.
//
// flag.StringVar's own value cannot: once the config file has written a value, the
// set holds it indistinguishably from a default, so "was -auth-token passed?" is
// unanswerable and nothing can tell whether the environment may fill the gap.
// Every write goes through Set, whoever makes it, so the recording is a property of
// the flag rather than a convention at each call site.
type inputValue struct {
	value string
	from  provided
}

// inputValue is used for -http, whose empty value is a meaningful request ("run
// the demo, serve nothing") and so has to be distinguishable from a default.
func (v *inputValue) String() string { return v.value }

// Set is the flag's parser AND the flag-source writer.
func (v *inputValue) Set(s string) error {
	v.value = s
	v.from.take(sourceFlag)
	return nil
}

// Get makes isIntFlag see a string.
func (v *inputValue) Get() any { return v.value }

// set is the write a non-flag source makes, recording that source.
func (v *inputValue) set(s string, from source) {
	v.value = s
	v.from.take(from)
}

func (v *inputValue) carried(s source) { v.from.take(s) }

// --- doc accessors -----------------------------------------------------------

// rootKey is the line-number key for a top-level key. The parser records
// "root.<key>"; topKeys and the lookups must agree with it.
func rootKey(key string) string { return "root." + key }

// tableKey is the line-number key for a key inside a table.
func tableKey(table, key string) string { return "[" + table + "]." + key }

func (d *configDoc) topKeys() []string {
	keys := make([]string, 0, len(d.top))
	for k := range d.top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// text is a value as the string a flag would have been given.
func (v configValue) text() string {
	switch v.Kind {
	case kindInt:
		return strconv.FormatInt(v.Int, 10)
	case kindArray:
		return strings.Join(v.Array, ",")
	case kindBool:
		return strconv.FormatBool(v.Bool)
	}
	return v.Str
}
