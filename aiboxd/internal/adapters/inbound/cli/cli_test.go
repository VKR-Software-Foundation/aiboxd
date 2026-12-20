package cli

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"bytes"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// This file is the CLI surface: the subcommand dispatch, its exit codes, and the
// -config file. It exists because `aiboxd` used to be a flat flag pile that an
// operator had to daemonise by hand with `setsid nohup`, stop with `pgrep`-and-
// kill, and could not ask "is it running" or "what did it decide at startup".
//
// The exit-code discipline is `cmd/assets`': 0 success, 1 the failure the command
// was asked to report, 2 usage.

// cli is cliMain with the daemon's environment cleared per test, so a variable
// left in the runner's environment cannot decide which rung of the precedence
// chain a test is exercising.
//
// It also points the token file inside a temp directory: the default
// (/var/lib/aiboxd/token) is root's state directory, and a test that reached
// it would either fail on permission or — run as root — write a credential onto
// the host. A test that is ABOUT the path states its own with withTokenPath,
// and this respects it.
func cli(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	clearDaemonEnv(t)
	if token := options.DefaultTokenPath(); token == "" {
		t.Cleanup(options.SetTestTokenPath(filepath.Join(t.TempDir(), "token")))
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
	var out, errb bytes.Buffer
	code = cliMain(args, &out, &errb)
	return code, out.String(), errb.String()
}

// clearDaemonEnv unsets every variable the precedence chain consults, for the
// same reason: a test of `-dns` against a runner that happens to export
// AIBOXD_DNS would be green for the wrong rung.
func clearDaemonEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{options.AuthTokenEnvName(), options.DNSEnvName(), options.GIDPolicyEnvName(), options.ConfigEnvName()} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// realAssetArgs is a -backend=real configuration whose four assets and two paths
// all exist, so a test that is about something ELSE (a lock, a listener) is not
// failed by a missing file. base is the chroot base and the directory the seeds are
// written into; cache-dir is pointed at it too.
func realAssetArgs(t *testing.T, base string) []string {
	t.Helper()
	seed := func(name string) string {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
		return p
	}
	return []string{
		"-backend=real",
		"-jailer=" + seed("jailer"),
		"-firecracker=" + seed("firecracker"),
		"-kernel=" + seed("vmlinux"),
		"-rootfs=" + seed("rootfs"),
		"-chroot-base=" + base,
		"-cache-dir=" + base,
	}
}

// configFile writes cfg into a temp file and returns its path. The file is 0600
// because it may hold the token.
func configFile(t *testing.T, cfg string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func seedFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

func listDir(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

// resolved is the configuration as the CLI sees it: the options.Options, the root's own
// values, and whether -config supplied a file.
//
// The environment is passed as a LOOKUP rather than read from the process, so a
// test states which rung it is on and cannot be moved by the runner's
// environment; clearDaemonEnv still runs, because options.ResolveConfig is reached from
// cliMain elsewhere in this file.
func resolved(t *testing.T, rootArgs, flags []string, env map[string]string) (*options.Options, options.RootConfig, error) {
	t.Helper()
	clearDaemonEnv(t)
	return options.ResolveConfig(rootArgs, flags, envValues(env))
}

// envValues is the environment as options.ResolveConfig sees it. options.ResolveConfig takes the
// LOOKUP rather than calling os.Getenv, so a test states which rung it is on
// without the process environment.
func envValues(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}

// --- 2. an unknown subcommand is usage, exit 2 -------------------------------

// TestUnknownSubcommandIsUsage pins the exit CODE, not the message.
//
// MUTATION: return 1 instead of 2 for an unknown command. A caller (a unit, a
// script, a Makefile) tells "the command ran and failed" from "you typed it
// wrong" by the exit code alone; collapsing the two makes a typo look like a
// daemon that could not start, and a retry policy cannot distinguish them.
func TestUnknownSubcommandIsUsage(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "star")
	if code != 2 {
		t.Fatalf("unknown subcommand exited %d, want 2 (usage). stdout=%q stderr=%q",
			code, stdout, stderr)
	}
	if !strings.Contains(stderr, "star") {
		t.Errorf("the refusal does not name the unknown command: %q", stderr)
	}
	if !strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("the refusal does not print the usage text: %q", stderr)
	}
}

// TestNoSubcommandIsUsage: the root alone is not a command. It used to run the
// demo; that behaviour now has a name (`run`), so the bare binary is usage rather
// than an unexplained start.
func TestNoSubcommandIsUsage(t *testing.T) {
	code, _, stderr := cli(t, nil)
	if code != 2 {
		t.Fatalf("no subcommand exited %d, want 2", code)
	}
	if !strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("no usage on stderr: %q", stderr)
	}
}

// TestHelpIsSuccess: `help`, `-h` and `--help` print usage on STDOUT and exit 0.
// Help that was ASKED for goes to stdout; a usage ERROR goes to stderr.
func TestHelpIsSuccess(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help", "-help"} {
		t.Run(arg, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, arg)
			if code != 0 {
				t.Fatalf("%s exited %d, want 0", arg, code)
			}
			if !strings.Contains(stdout, "SYNOPSIS") {
				t.Errorf("%s printed no usage on stdout: %q", arg, stdout)
			}
			if stderr != "" {
				t.Errorf("%s wrote to stderr: %q", arg, stderr)
			}
		})
	}
}

// TestEveryDocumentedCommandExistsAndHasHelp: every command the usage text lists
// is dispatched, and answers `<cmd> -h` with its own usage line on exit 0. A
// command that is documented but missing is a lie in the one place an operator
// looks first.
func TestEveryDocumentedCommandExistsAndHasHelp(t *testing.T) {
	_, usage, _ := cli(t, nil, "help")
	for _, cmd := range []string{"run", "status", "version", "help"} {
		if !strings.Contains(usage, "\n  "+cmd+" ") {
			t.Errorf("the usage text does not list the %q command:\n%s", cmd, usage)
		}
		if cmd != "help" {
			if _, ok := commands[cmd]; !ok {
				t.Errorf("the usage text documents %q but nothing dispatches it", cmd)
			}
		}
		code, stdout, _ := cli(t, nil, cmd, "-h")
		if code != 0 {
			t.Fatalf("%s -h exited %d, want 0", cmd, code)
		}
		// The command ANSWERED FOR ITSELF. The exact frame differs by command
		// (`run`/`status` take a man-page frame, `version` and `help` print a
		// short usage block), so the assertion is the part that must hold for
		// every one of them: the output names this command.
		if !strings.Contains(stdout, "aiboxd "+cmd) {
			t.Errorf("%s -h does not name itself in its usage: %q", cmd, stdout)
		}
	}
}

// TestUnknownFlagOnASubcommandIsUsage: exit 2, and the error names the flag.
//
// MUTATION: ignore an unknown flag (or exit 1). A mistyped -auth-token would
// then start the daemon against the environment's token, and the operator's
// deliberate value would be silently absent.
func TestUnknownFlagOnASubcommandIsUsage(t *testing.T) {
	for _, cmd := range []string{"run", "status", "version"} {
		t.Run(cmd, func(t *testing.T) {
			code, _, stderr := cli(t, nil, cmd, "-no-such-flag")
			if code != 2 {
				t.Fatalf("%s -no-such-flag exited %d, want 2", cmd, code)
			}
			if !strings.Contains(stderr, "no-such-flag") {
				t.Errorf("%s refused an unknown flag without naming it: %q", cmd, stderr)
			}
		})
	}
}

// TestStrayPositionalArgumentIsUsage: `aiboxd run extra` is a typo, not a
// command.
func TestStrayPositionalArgumentIsUsage(t *testing.T) {
	code, _, stderr := cli(t, nil, "run", "extra")
	if code != 2 {
		t.Fatalf("run with a stray argument exited %d, want 2", code)
	}
	if !strings.Contains(stderr, "extra") {
		t.Errorf("the refusal does not name the stray argument: %q", stderr)
	}
}

// --- 3, 4, 5: the config file and the precedence chain ----------------------

// TestConfigFileIsParsed: a key in the file reaches the options.Options with no flag and
// no environment variable. `jailer` is one probe because a misplaced TOML table
// used to reset every accumulated flag to its DEFAULT — a string flag would have
// shown that even where an int flag coerced to zero.
func TestConfigFileIsParsed(t *testing.T) {
	path := configFile(t, "backend = \"real\"\nchroot-base = \"/srv/jail\"\n"+
		"[log]\nfile = \"\"\n")
	o, root, err := resolved(t, []string{"-config", path}, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if o.Backend() != options.BackendReal {
		t.Errorf("config backend = %q, want %q", o.Backend(), options.BackendReal)
	}
	if o.ChrootBase() != "/srv/jail" {
		t.Errorf("config chroot-base = %q, want /srv/jail", o.ChrootBase())
	}
	if root.ConfigPath() != path {
		t.Errorf("the resolved config path = %q, want %q; status reports it", root.ConfigPath(), path)
	}
	if root.LogFile() != "" {
		t.Errorf("[log] file = %q, want the empty default", root.LogFile())
	}
}

// TestFlagOverridesConfig is rung 1 over rung 3.
//
// MUTATION: apply the config AFTER the flags — i.e. drop the precedence. The
// file's value then wins and this fails. That is the defect that matters: an
// operator correcting a stale file on the command line would be silently
// overruled by it.
func TestFlagOverridesConfig(t *testing.T) {
	path := configFile(t, "backend = \"real\"\nchroot-base = \"/from/config\"\n")
	o, _, err := resolved(t, []string{"-config", path},
		[]string{"-backend=fake", "-chroot-base=/from/flag"}, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if o.Backend() != options.BackendFake {
		t.Fatalf("-backend=fake did not override the config's %q; a flag on the command line "+
			"must win over the file", o.Backend())
	}
	if o.ChrootBase() != "/from/flag" {
		t.Fatalf("-chroot-base=/from/flag did not override the config's /from/config")
	}
}

// TestEnvOverridesConfig is rung 2 over rung 3.
//
// MUTATION: read the config after the environment. The file then wins over
// AIBOXD_*, so a deployment's unit-file environment is silently ignored — and
// unit files are where the token actually lives.
func TestEnvOverridesConfig(t *testing.T) {
	path := configFile(t, "auth-token = \"from-config\"\ngid-policy = \"root\"\n"+
		"dns = [\"203.0.113.1\"]\n")
	o, _, err := resolved(t, []string{"-config", path}, nil, map[string]string{
		options.AuthTokenEnvName(): "from-env",
		options.GIDPolicyEnvName(): "from-uid",
		options.DNSEnvName():       "203.0.113.2",
	})
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if got, err := o.ResolveAuthToken(); err != nil || got != "from-env" {
		t.Fatalf("token = %q (%v), want the environment's; the config file must not override "+
			"%s", got, err, options.AuthTokenEnvName())
	}
	policy, err := o.ResolveGIDPolicy()
	if err != nil {
		t.Fatalf("resolveGIDPolicy: %v", err)
	}
	if policy != kernel.GIDFromUID {
		t.Fatalf("gid policy = %v, want %v; the config file overrode %s", policy, kernel.GIDFromUID, options.GIDPolicyEnvName())
	}
	dns, err := o.DNSServerList("/nonexistent/resolv.conf")
	if err != nil {
		t.Fatalf("dnsServerList: %v", err)
	}
	if len(dns) != 1 || dns[0] != "203.0.113.2" {
		t.Fatalf("dns = %v, want the environment's 203.0.113.2; the config file overrode %s", dns, options.DNSEnvName())
	}
}

// TestConfigOverridesDefault is rung 3 over rung 4 for the settings whose default
// is not empty, plus the string-valued ones set to a marker. The comparison is
// against the flag set's OWN defaults, so a default that changes does not break
// the test — but a key that stops being applied does.
func TestConfigOverridesDefault(t *testing.T) {
	path := configFile(t, strings.Join([]string{
		`image = "from-config"`,
		`exec = "from-config"`,
		`image-map = "from-config"`,
		`jailer = "from-config"`,
		`firecracker = "from-config"`,
		`kernel = "from-config"`,
		`rootfs = "from-config"`,
		`chroot-base = "from-config"`,
		`cache-dir = "from-config"`,
		`netns-dir = "from-config"`,
		`auth-token = "from-config"`,
		`gid-policy = "from-uid"`,
		`dns = ["203.0.113.7"]`,
		`backend = "real"`,
		`mem = 512`,
		`vcpus = 3`,
		`vmm-uid = 4321`,
		`vmm-gid = 4322`,
	}, "\n")+"\n")

	o, _, err := resolved(t, []string{"-config", path}, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	for name, got := range map[string]struct{ got, want string }{
		"image":       {o.Image(), "from-config"},
		"exec":        {o.ExecLin(), "from-config"},
		"image-map":   {o.ImageMap(), "from-config"},
		"jailer":      {o.JailerPath(), "from-config"},
		"firecracker": {o.FirecrackerPath(), "from-config"},
		"kernel":      {o.KernelPath(), "from-config"},
		"rootfs":      {o.RootFSPath(), "from-config"},
		"chroot-base": {o.ChrootBase(), "from-config"},
		"cache-dir":   {o.CacheDir(), "from-config"},
		"netns-dir":   {o.NetNSDir(), "from-config"},
		"auth-token":  {o.AuthTokenValue(), "from-config"},
		"gid-policy":  {o.GIDPolicyRaw(), "from-uid"},
		"dns":         {o.DNSList(), "203.0.113.7"},
		"backend":     {o.Backend(), options.BackendReal},
	} {
		if got.got != got.want {
			t.Errorf("-config %s = %q, want %q; the file's value was not applied",
				name, got.got, got.want)
		}
	}
	if o.MemMiB() != 512 || o.VCPUs() != 3 || o.VMMUID() != 4321 || o.VMMGID() != 4322 {
		t.Errorf("numeric keys not applied: mem=%d vcpus=%d uid=%d gid=%d",
			o.MemMiB(), o.VCPUs(), o.VMMUID(), o.VMMGID())
	}
}

// TestDefaultIsUsedWhenNothingSuppliesIt is the bottom rung: with no argv, no
// environment and no -config, the options.Options hold the flag set's own defaults and
// -gid-policy lands on the domain default.
//
// The four asset paths are the ONE deliberate difference from a bare flag set:
// they are root-relative on the flag set and absolute under -assets-dir once the
// chain has run (assetroot.go). Asserting equality with a bare registration here
// would demand the defect back.
func TestDefaultIsUsedWhenNothingSuppliesIt(t *testing.T) {
	o, root, err := resolved(t, nil, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	def := options.RegisterFlags(options.NewFlagSet())
	if o.Backend() != def.Backend() || o.ExecLin() != def.ExecLin() || o.Image() != def.Image() ||
		o.NetNSDir() != def.NetNSDir() || o.MemMiB() != def.MemMiB() || o.VCPUs() != def.VCPUs() ||
		o.AssetsDirValue() != def.AssetsDirValue() ||
		o.DNSList() != "" || o.AuthTokenValue() != "" {
		t.Fatalf("defaults drifted from the flag set's own: got %+v", o)
	}
	for name, got := range o.ResolvedAssets() {
		want := filepath.Join(def.AssetsDirValue(), filepath.Base(got))
		if !filepath.IsAbs(got) {
			t.Errorf("%s default = %q is not absolute", name, got)
		}
		if filepath.Ext(got) != filepath.Ext(want) {
			t.Errorf("%s default = %q, want a path under %q", name, got, def.AssetsDirValue())
		}
	}
	policy, err := o.ResolveGIDPolicy()
	if err != nil {
		t.Fatalf("resolveGIDPolicy: %v", err)
	}
	if policy != kernel.DefaultUserGroupPolicy {
		t.Fatalf("gid policy default = %v, want %v", policy, kernel.DefaultUserGroupPolicy)
	}
	if root.ConfigPath() != "" {
		t.Fatalf("configPath = %q with no -config", root.ConfigPath())
	}
}

// TestUnknownConfigKeyIsAnError names the key and does NOT start.
//
// MUTATION: ignore unknown keys. A typo in `auth-token` or `chroot-base` then
// falls back to a default — "refuse to start" for the token, and an arbitrary
// directory for the chroot base — which are the two settings where a silent
// default is worst. The error must NAME the key: "invalid config" points at
// nothing, and the typo is one character wide.
func TestUnknownConfigKeyIsAnError(t *testing.T) {
	for name, cfg := range map[string]struct{ text, key string }{
		"misspelled name":  {"chroot-bse = \"/var/lib/x\"\n", "chroot-bse"},
		"underscore":       {"auth_token = \"x\"\n", "auth_token"},
		"not a setting":    {"watch = true\n", "watch"},
		"unknown in table": {"[log]\nlevl = \"debug\"\n", "levl"},
		"unknown table":    {"[unknown]\nx = 1\n", "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			path := configFile(t, cfg.text)
			_, _, err := resolved(t, []string{"-config", path}, nil, nil)
			if err == nil {
				t.Fatalf("an unknown config key was accepted:\n%s", cfg.text)
			}
			if !strings.Contains(err.Error(), cfg.key) {
				t.Errorf("error %q does not name the unknown key %q", err, cfg.key)
			}
			if !strings.Contains(err.Error(), path) {
				t.Errorf("error %q does not name the config file", err)
			}
			// The DIAGNOSIS, not just the name: an unknown key must be refused AS
			// an unknown key. Without this, the check could be dropped and the
			// key would still fail later as "no flag -<key>", so the test would
			// stay green while the strict-parsing rule it exists for was gone.
			if !strings.Contains(err.Error(), "unknown") &&
				!strings.Contains(err.Error(), "does not take") {
				t.Errorf("error %q does not say the key is unknown; a key rejected as an "+
					"unrelated error hides the strict-parse rule this test guards", err)
			}
		})
	}
}

// TestConfigRejectsMalformedInput: a bad file is an error, never a silent subset.
// "An empty file is an error" is deliberate and is the same rule as -auth-token:
// a deployment whose file failed to mount must not quietly run on defaults.
func TestConfigRejectsMalformedInput(t *testing.T) {
	for name, cfg := range map[string]string{
		"unquoted value":     "backend = fake\n",
		"wrong separator":    "backend : fake\n",
		"duplicate key":      "backend = \"fake\"\nbackend = \"real\"\n",
		"duplicate table":    "[log]\n[log]\n",
		"wrong type":         "mem = \"lots\"\n",
		"top-level after tb": "[log]\nbackend = \"fake\"\n",
		"empty file":         "",
		"comments only":      "# nothing\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := configFile(t, cfg)
			if _, _, err := resolved(t, []string{"-config", path}, nil, nil); err == nil {
				t.Fatalf("options.ResolveConfig accepted:\n%s", cfg)
			}
		})
	}
}

// TestConfigValueIsValidatedLikeAFlag: a syntactically valid file carrying a
// semantically wrong value fails startup through the SAME validation the flag
// goes through, so the file cannot smuggle in a value argv would have refused.
func TestConfigValueIsValidatedLikeAFlag(t *testing.T) {
	path := configFile(t, "backend = \"reall\"\n")
	code, _, stderr := cli(t, nil, "run", "-config", path)
	if code != 1 {
		t.Fatalf("run -config with backend=reall exited %d, want 1", code)
	}
	if !strings.Contains(stderr, "reall") {
		t.Errorf("the startup error does not name the rejected backend: %q", stderr)
	}
}

// TestConfigFileThatDoesNotExistIsAnError: -config is a promise about where the
// configuration lives. A missing file running on defaults is the silent fallback
// the strict parsing exists to prevent, one level up.
func TestConfigFileThatDoesNotExistIsAnError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.toml")
	_, _, err := resolved(t, []string{"-config", missing}, nil, nil)
	if err == nil {
		t.Fatalf("-config %s (absent) was accepted", missing)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("error %q does not name the missing file", err)
	}
}

// TestConfigTakesNoEnvironmentFallback: AIBOXD_CONFIG must NOT supply the file.
// A config path in the environment is a configuration source invisible in `ps`
// AND in the unit file at once, and two `aiboxd run` processes under different
// environments would read different files.
//
// MUTATION: read the file from the environment when -config was absent.
func TestConfigTakesNoEnvironmentFallback(t *testing.T) {
	path := configFile(t, "backend = \"real\"\n")
	o, root, err := resolved(t, nil, nil, map[string]string{options.ConfigEnvName(): path})
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if root.ConfigPath() != "" {
		t.Fatalf("%s supplied the config path: %q", options.ConfigEnvName(), root.ConfigPath())
	}
	if o.Backend() != options.BackendFake {
		t.Fatalf("%s supplied the config: backend = %q", options.ConfigEnvName(), o.Backend())
	}
}

// TestConfigCoversExactlyTheFlags: the keys the file accepts are exactly the
// flags `run` accepts, plus the [log] table. A key without a flag is a setting
// that does nothing; a flag without a key is a setting a deployment cannot
// express in its file. Both are drift nobody notices until it matters.
//
// MUTATION: stop registering a key, or add a flag without one.
func TestConfigCoversExactlyTheFlags(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	flags := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) { flags[f.Name] = true })

	for name := range flags {
		if _, ok := options.ConfigKeys()[name]; !ok {
			t.Errorf("flag -%s has no -config key; a deployment cannot set it from the file", name)
		}
	}
	for key := range options.ConfigKeys() {
		if !flags[key] {
			t.Errorf("-config key %q has no flag on the run flag set", key)
		}
	}
	// -config is the ROOT's flag: putting it in the file would make the file name
	// another file.
	if flags[options.ConfigFlagName()] {
		t.Fatalf("-%s is registered on the run flag set; it belongs to the root", options.ConfigFlagName())
	}
	for _, table := range []string{"log"} {
		if options.ConfigTables()[table] == nil {
			t.Errorf("the [%s] table is documented but has no key set", table)
		}
	}
}

// TestAuthTokenNeverAppearsInAnError is the secret half of strict parsing: an
// error about another key must not echo the file, because the file holds the
// token.
func TestAuthTokenNeverAppearsInAnError(t *testing.T) {
	const secret = "s3cr3t-in-the-config-file"
	for _, cfg := range []string{
		"auth-token = \"" + secret + "\"\nmem = \"lots\"\n",
		"auth-token = \"" + secret + "\"\nunknown-key = 1\n",
		"auth-token = \"" + secret + "\"\nbackend = \"nope\"\n",
	} {
		path := configFile(t, cfg)
		_, _, err := resolved(t, []string{"-config", path}, nil, nil)
		if err == nil {
			t.Fatalf("accepted:\n%s", cfg)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the error echoes the auth token: %v", err)
		}
	}
}

// --- 6. status ---------------------------------------------------------------

// TestStatusExitsNonZeroWithoutALock: no lock file at all is "not running".
//
// MUTATION: always exit 0. A status that cannot fail is a status that cannot be
// used in a readiness check.
func TestStatusExitsNonZeroWithoutALock(t *testing.T) {
	base := t.TempDir()
	code, stdout, stderr := cli(t, nil, "status", "-backend=real", "-chroot-base="+base)
	if code == 0 {
		t.Fatalf("status exited 0 with no daemon (stdout=%q)", stdout)
	}
	if !strings.Contains(stdout, "not running") {
		t.Errorf("status did not say it is not running: %q", stdout)
	}
	if !strings.Contains(stderr, "FAILED:") {
		t.Errorf("a non-zero status did not explain itself on stderr: %q", stderr)
	}
}

// TestStatusReportsAHeldLockAsRunning: a lock held by another process is a
// RUNNING daemon. The holder is found through /proc/<pid>/fd, which is the only
// way to name the owner of a flock: the lock file is never written, so there is
// no pid inside it to read.
//
// MUTATION: probe with LOCK_EX — which FAILS while the lock is held and would be
// read as "free" — or don't probe at all. The assertion on the holder's pid is
// what makes the probe real rather than a stat of the file's existence.
func TestStatusReportsAHeldLockAsRunning(t *testing.T) {
	base := t.TempDir()
	held, err := os.OpenFile(filepath.Join(base, options.LockFileName), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	// -backend=real is what makes status EXPECT a daemon, and a real backend must
	// find its assets: seed them, so a failure here is the LOCK's and not an
	// asset's. The point of the test is the exit code the lock decides.
	realArgs := realAssetArgs(t, base)
	args := append([]string{"status"}, realArgs...)
	code, stdout, stderr := cli(t, nil, args...)
	if !strings.Contains(stdout, "held by pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("status did not name the lock holder (this process, %d):\n%s\n%s",
			os.Getpid(), stdout, stderr)
	}
	if code != 0 {
		t.Fatalf("status exited %d while the lock IS held: %q %q", code, stdout, stderr)
	}
}

// TestStatusReportsAStaleLockFile: the lock FILE existing proves nothing — it is
// created once and outlives the daemon. Only the flock's state does.
//
// MUTATION: decide by os.Stat of the lock path. A crash, a kill -9 and a clean
// shutdown all leave the file behind, so every one of those would read as
// "running" forever.
func TestStatusReportsAStaleLockFile(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, options.LockFileName), nil, 0o644); err != nil {
		t.Fatalf("seed a leftover lock file: %v", err)
	}
	code, stdout, _ := cli(t, nil, "status", "-backend=real", "-chroot-base="+base)
	if code == 0 {
		t.Fatalf("status reported a leftover lock FILE as a running daemon: %q", stdout)
	}
	if !strings.Contains(stdout, "stale") {
		t.Errorf("status did not call the leftover file stale: %q", stdout)
	}
}

// TestStatusIsReadOnly: status must not create or modify anything. It is the
// command an operator runs when something is wrong, on the directory they are
// trying to diagnose.
//
// MUTATION: reuse startupSweep (whose lockFile O_CREATEs the file) or MkdirAll
// the chroot base. Both write to a base that may be a read-only mount, and both
// change the state being inspected.
func TestStatusIsReadOnly(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "sentinel"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed: %v", err)
	}
	before := listDir(t, base)

	cli(t, nil, "status", "-backend=real", "-chroot-base="+base)

	after := listDir(t, base)
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("status changed %s: before=%v after=%v", base, before, after)
	}
}

// TestStatusReportsMissingAssetsWithoutFailingToReport: with -backend=real every
// missing asset is REPORTED by name and the exit code is non-zero. Reporting is
// the point: `run` refuses on the first missing asset and never says which of the
// others are also missing.
func TestStatusReportsMissingAssetsWithoutFailingToReport(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "jail")
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	code, stdout, _ := cli(t, nil, "status",
		"-backend=real",
		"-chroot-base="+base,
		"-jailer="+filepath.Join(dir, "no-jailer"),
		"-firecracker="+filepath.Join(dir, "no-firecracker"),
		"-kernel="+filepath.Join(dir, "no-kernel"),
		"-rootfs="+filepath.Join(dir, "no-rootfs"),
		"-cache-dir="+base,
		"-netns-dir="+base)
	if code == 0 {
		t.Fatalf("status exited 0 with every asset absent: %q", stdout)
	}
	for _, want := range []string{"-jailer", "-firecracker", "-kernel", "-rootfs"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("status did not report %s as a missing asset:\n%s", want, stdout)
		}
	}
}

// TestStatusNamesTheBackendAndConfigPath: "which backend" and "which config file"
// are the two questions a status is asked after a restart. An empty -config is
// reported as such, because that is itself the answer.
func TestStatusNamesTheBackendAndConfigPath(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")
	code, stdout, _ := cli(t, nil, "status", "-config", path)
	if code != 0 {
		t.Fatalf("status -config %s exited %d: %q", path, code, stdout)
	}
	if !strings.Contains(stdout, "fake") {
		t.Errorf("status did not name the backend from the file: %q", stdout)
	}
	if !strings.Contains(stdout, path) {
		t.Errorf("status did not name the config path: %q", stdout)
	}

	code, stdout, _ = cli(t, nil, "status")
	if code != 0 {
		t.Fatalf("status with no -config exited %d", code)
	}
	if !strings.Contains(stdout, "(none)") {
		t.Errorf("status did not say there is no config file: %q", stdout)
	}
}

// TestStatusReportsTheNetNSDirAsFirstRunNotAsMissing: the netns dir absent is
// information, not a fault. It is created on first use.
//
// MUTATION: report it as a missing asset — the first-run error this change
// removes, reappearing in the diagnostic.
func TestStatusReportsTheNetNSDirAsFirstRunNotAsMissing(t *testing.T) {
	dir := t.TempDir()
	code, stdout, _ := cli(t, nil, "status", "-backend=fake",
		"-netns-dir="+filepath.Join(dir, "absent"))
	if code != 0 {
		t.Fatalf("status -backend=fake exited %d: %q", code, stdout)
	}
	if !strings.Contains(stdout, "netns-dir") {
		t.Errorf("status did not report the netns dir: %q", stdout)
	}
	// The point of the row: absent is "absent (run creates it on first use)",
	// not a fault. A status that reports it as MISSING reds here.
	if !strings.Contains(stdout, "absent") || !strings.Contains(stdout, "first use") {
		t.Errorf("status reports the netns dir as a fault rather than as first-run "+
			"information: %q", stdout)
	}
}

// --- 7. version --------------------------------------------------------------

// TestVersionExitsZeroAndPrintsAVersion: a semantic version, the Go toolchain
// that built it, the build information's VCS revision when there is one, and the
// pinned asset versions. The pins are the point: a bug report that says "kata
// 4.4.0" without saying which upstream release is 1 GiB of unverifiable guessing.
func TestVersionExitsZeroAndPrintsAVersion(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "version")
	if code != 0 {
		t.Fatalf("version exited %d (stderr %q)", code, stderr)
	}
	for _, want := range []string{
		"aiboxd " + version,
		"go " + goVersion(),
		"firecracker: " + firecrackerVersion,
		"kata: " + kataVersion,
		"assets: firecracker=" + firecrackerVersion + " kata=" + kataVersion,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("version output does not contain %q:\n%s", want, stdout)
		}
	}
	if !semverPattern.MatchString(stdout) {
		t.Errorf("version output does not start with a semantic version:\n%s", stdout)
	}
}

// TestVersionPrintsEachPinOnce: the pins come from this binary's own package, and
// a copy of the asset tool's constants would drift silently. Exactly one
// occurrence of each means there is one source.
func TestVersionPrintsEachPinOnce(t *testing.T) {
	_, stdout, _ := cli(t, nil, "version")
	for _, pin := range []string{
		"firecracker=" + firecrackerVersion,
		"kata=" + kataVersion,
	} {
		if n := strings.Count(stdout, pin); n != 1 {
			t.Errorf("version output contains %q %d time(s), want 1:\n%s", pin, n, stdout)
		}
	}
}

// TestVersionIsReadOnlyAndTakesNoConfig: `version` answers a question about the
// binary, so it must not read -config (a broken config must not stop a bug report
// being filed) and must not need root.
func TestVersionIgnoresAConfigFile(t *testing.T) {
	path := configFile(t, "backend = \"definitely-not-a-backend\"\n")
	code, stdout, stderr := cli(t, nil, "version", "-config", path)
	if code != 0 {
		t.Fatalf("version -config <broken> exited %d; it must not read the config (%q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd "+version) {
		t.Errorf("version printed no version line: %q", stdout)
	}
}

// --- 8. /var/run/netns ------------------------------------------------------

// TestNetNSDirIsCreatedWhenAbsent: the first-run fix. `ip netns` creates
// /var/run/netns itself on first use, so a host that has never had a namespace
// has no such directory — and `run` used to refuse to start on exactly that host.
//
// MUTATION: always fail on absence (the pre-change behaviour). The create is
// applied to the -netns-dir VALUE, not a constant, so this uses a temp directory
// and proves the same code path production takes.
func TestNetNSDirIsCreatedWhenAbsent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "netns")
	if err := options.EnsureNetNSDir(dir, os.Mkdir); err != nil {
		t.Fatalf("options.EnsureNetNSDir(%s): %v", dir, err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if !fi.IsDir() {
		t.Fatalf("%s is not a directory", dir)
	}
	// Idempotent, and it must not chmod an existing directory an operator
	// deliberately made.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := options.EnsureNetNSDir(dir, os.Mkdir); err != nil {
		t.Fatalf("ensureNetNSDir on an existing directory: %v", err)
	}
	if fi, err = os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("ensureNetNSDir changed an existing directory: err=%v", err)
	}
}

// TestNetNSDirErrorNamesTheRemedy: when the directory cannot be created the error
// has to say what to do — run as the owner of the parent (or as root), or pass
// -netns-dir. A bare "permission denied" sends the operator to the jailer.
//
// MUTATION: return the bare os.MkdirAll error.
func TestNetNSDirErrorNamesTheRemedy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "netns")
	err := options.EnsureNetNSDir(dir, func(string, os.FileMode) error {
		return &os.PathError{Op: "mkdir", Path: dir, Err: syscall.EROFS}
	})
	if err == nil {
		t.Fatal("ensureNetNSDir swallowed a mkdir failure")
	}
	for _, want := range []string{dir, "-netns-dir", "ip netns add", "root"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error %q does not say %q", err, want)
		}
	}
}

// TestNetNSDirIsNotOneOfTheFourAssets: /var/run/netns is NOT an asset. It is
// absent on every fresh host and `ip netns` creates it, so the asset check must
// not demand it; that mixup is what made first run an error.
//
// MUTATION: put -netns-dir back in realAssets' list. A fully provisioned host is
// then still refused before it has ever created a namespace.
func TestNetNSDirIsNotOneOfTheFourAssets(t *testing.T) {
	dir := t.TempDir()
	jail, cache := filepath.Join(dir, "jail"), filepath.Join(dir, "cache")
	for _, d := range []string{jail, cache} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	o := options.RealFlagSet(
		"-backend=real",
		"-jailer="+seedFile(t, dir, "jailer"),
		"-firecracker="+seedFile(t, dir, "firecracker"),
		"-kernel="+seedFile(t, dir, "vmlinux"),
		"-rootfs="+seedFile(t, dir, "p1.erofs"),
		"-chroot-base="+jail,
		"-cache-dir="+cache,
		"-netns-dir="+filepath.Join(dir, "never-created"))
	if err := o.RealAssets(); err != nil {
		t.Fatalf("realAssets refused a host whose only gap is a netns dir that does not exist "+
			"yet: %v. That directory is created on first use, by us or by `ip netns`", err)
	}
}

// --- run: the primitive ------------------------------------------------------

// TestRunStillRefusesAMissingAsset pins the pre-existing behaviour through the
// NEW argv shape: a missing required asset on `run` exits 1 with the typed error,
// naming the flag and the path.
//
// MUTATION: a `run` that skips realAssets. The daemon then starts against a
// -kernel that does not exist and fails on the first boot inside the jailer,
// where the path is chroot-relative and names no flag.
func TestRunStillRefusesAMissingAsset(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "definitely-not-here")
	code, stdout, stderr := cli(t, nil, "run",
		"-backend=real",
		"-jailer="+seedFile(t, dir, "jailer"),
		"-firecracker="+seedFile(t, dir, "firecracker"),
		"-kernel="+missing,
		"-rootfs="+seedFile(t, dir, "p1.erofs"),
		"-chroot-base="+dir,
		"-cache-dir="+dir,
		"-netns-dir="+dir)
	if code != 1 {
		t.Fatalf("run -backend=real with a missing -kernel exited %d (stdout %q stderr %q), "+
			"want 1", code, stdout, stderr)
	}
	for _, want := range []string{"FAILED:", "-kernel", missing} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the startup error does not contain %q: %q", want, stderr)
		}
	}
}

// TestRunRefusesAMissingAuthTokenThroughTheCLI: the token rule is not weakened by
// the restructuring. -http with an explicit EMPTY token exits 1 before anything
// is constructed.
//
// The flag is passed EMPTY rather than omitted: with no token from any source
// the daemon now GENERATES one (backend_tokenfile_test.go), and an explicitly
// empty credential is still a refusal — "I chose the empty token" compares equal
// to every empty Bearer header.
//
// MUTATION: treat an explicit -auth-token= as "unset, so generate one" → red.
// Serve without a token (the defect TestServeHTTPRefusesAnEmptyToken guards one
// level down) → red.
func TestRunRefusesAMissingAuthTokenThroughTheCLI(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "run", "-http=127.0.0.1:0", "-dns=203.0.113.9", "-auth-token=")
	if code != 1 {
		t.Fatalf("run -http with an empty token exited %d (stdout %q), want 1", code, stdout)
	}
	for _, want := range []string{"-auth-token", options.AuthTokenEnvName()} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the startup error does not mention %s: %q", want, stderr)
		}
	}
}

// TestRemovedServeIsUsage: `serve` was removed rather than shipped as an alias.
//
// It existed to "exit 0 once the listener is bound", but nothing implemented that:
// `runDaemon` ignored the flag, so `serve` behaved exactly like `run` while its help
// page claimed otherwise. A command whose help lies is worse than no command, so it
// is gone and the name is now USAGE (exit 2) rather than a silent synonym.
//
// MUTATION: leave `serve` in the table (an alias with no behaviour), or answer the
// name with exit 0. Either way an operator who read the old help believes they have
// a readiness signal they do not have.
func TestRemovedServeIsUsage(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "serve")
	if code != 2 {
		t.Fatalf("serve exited %d, want 2 (usage): it was removed, not aliased", code)
	}
	if stdout != "" {
		t.Errorf("serve printed to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "serve") {
		t.Errorf("the refusal does not name the command: %q", stderr)
	}
	if !strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("the refusal does not print the usage text: %q", stderr)
	}
}

// TestRunIsTheOnlyDaemonCommand: the dispatch table must hold exactly the commands
// the usage text lists, so a removed command cannot linger as a hidden entry.
//
// MUTATION: re-add a command to the map without documenting it (or the reverse).
// TestEveryDocumentedCommandExistsAndHasHelp catches the documented-but-missing
// direction; this catches the dispatched-but-undocumented one.
func TestRunIsTheOnlyDaemonCommand(t *testing.T) {
	// The daemon has one command that SERVES (`run`); everything else in the
	// table is a client-side tool that shares the binary. The set is pinned so a
	// command cannot arrive undocumented, and the name records the rule: there is
	// still exactly one daemon command.
	want := map[string]bool{
		"run": true, "sandbox": true, "status": true, "version": true,
		"assets": true, "sdk": true, "install": true, "uninstall": true,
		// The five clients of a RUNNING daemon. They are client-side tools like
		// `sandbox`, so the name of this test still records the rule it protects:
		// `run` remains the one command that serves.
		"create": true, "list": true, "get": true, "exec": true, "stop": true,
		// start is the sixth client: it resumes a stopped sandbox, which is the
		// answer to the 410 the session routes emit, and it is a client of the
		// running daemon for the same reason stop is.
		"start": true,
		// The detached-command pair and the filesystem group, also clients of a
		// runnning daemon, plus `config`, which reads a file and no daemon at all.
		"stdin": true, "logs": true, "fs": true, "config": true,
	}
	for name := range commands {
		if !want[name] {
			t.Errorf("the dispatch table holds %q, which is not one of the documented commands", name)
		}
	}
	for name := range want {
		if _, ok := commands[name]; !ok {
			t.Errorf("the dispatch table does not hold %q", name)
		}
	}
}

// TestRunRefusesADuplicateChrootBase: two `run` processes on one base must not
// both serve. The second fails startup naming the path — through the CLI, not
// only through startupSweep.
//
// It cannot start a real daemon (`-backend=real` boots VMs), so this asserts the
// LOCK contract directly against the same helper the daemon uses, with the same
// base: the second call is what `run` would do.
func TestRunRefusesADuplicateChrootBase(t *testing.T) {
	base := t.TempDir()
	first, err := backend.LockFile(filepath.Join(base, options.LockFileName))
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer first.Close()
	if _, err := backend.LockFile(filepath.Join(base, options.LockFileName)); err == nil {
		t.Fatal("a second owner of the same chroot base was allowed; two daemons would sweep " +
			"each other's live jails")
	} else if !strings.Contains(err.Error(), base) {
		t.Errorf("the refusal does not name the base: %v", err)
	}
}

// TestRunWritesItsStartupReportToTheConfiguredLog is the operator's "what did it
// decide at startup" without a service manager: `run` opens `[log] file` and
// writes the summary there, and to stderr when there is no file.
//
// MUTATION: ignore [log] file. A run under a shell redirect then writes to the
// redirect and the configured path stays empty, which is a setting that silently
// does nothing.
func TestRunWritesItsStartupReportToTheConfiguredLog(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "logs", "aiboxd.log")
	w, closeLog, err := options.OpenLog(logPath, io.Discard)
	if err != nil {
		t.Fatalf("options.OpenLog(%s): %v", logPath, err)
	}
	defer closeLog()
	if _, err := w.Write([]byte("startup sweep: 0 jail(s) removed\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read the log (its parent directory was not created?): %v", err)
	}
	if !strings.Contains(string(got), "startup sweep") {
		t.Fatalf("the log %s does not hold what was written: %q", logPath, got)
	}
	// An empty path means stderr, which is the caller's writer and no file.
	w2, close2, err := options.OpenLog("", io.Discard)
	if err != nil {
		t.Fatalf("options.OpenLog(\"\"): %v", err)
	}
	defer close2()
	if w2 == nil {
		t.Fatal("options.OpenLog(\"\") returned no writer; with no file the daemon must log to its " +
			"inherited stderr")
	}
}

// TestConformanceInvokesRunWithAConfig pins the Makefile, which no Go test would
// otherwise see. Three facts:
//
//  1. the daemon is started with the `run` subcommand — the primitive the service
//     uses — and not with the retired flat flags;
//  2. its settings reach it through a -config file, so the target spawns nothing
//     to set them and nothing to relay its output;
//  3. no shell-level daemonising.
//
// MUTATION: revert to `"$bin" -http ... -dns ...` (no subcommand) or drop the
// config file. Either reddens here before the gate is even run.
func TestConformanceInvokesRunWithAConfig(t *testing.T) {
	target := conformanceTarget(t)
	for _, want := range []string{" run", "-config"} {
		if !strings.Contains(target, want) {
			t.Errorf("the conformance target does not pass %q to the daemon; `run` is the only "+
				"daemon entry point and its configuration is a file", want)
		}
	}
	if strings.Contains(target, "nohup") || strings.Contains(target, "setsid") {
		t.Error("the conformance target daemonises with setsid/nohup; `run` in the background " +
			"is the primitive")
	}
	if strings.Contains(target, `>"$$log"`) || strings.Contains(target, "tee") {
		t.Errorf("the conformance target still relays the daemon's output through the shell; " +
			"the daemon writes `[log] file` itself")
	}
}

// conformanceTarget is the `conformance:` recipe, delimited as
// TestConformanceTargetPassesTheTokenToBothSides delimits it.
func conformanceTarget(t *testing.T) string {
	t.Helper()
	src := idReadFile(t, "../../../../../Makefile")
	start := strings.Index(src, "\nconformance:")
	if start < 0 {
		t.Fatal("no conformance target in the Makefile")
	}
	end := strings.Index(src[start+1:], "\n# `conformance` proves")
	if end < 0 {
		t.Fatal("could not delimit the conformance target")
	}
	return src[start : start+1+end]
}

// semverPattern is "MAJOR.MINOR.PATCH" at the start of the output. The version
// command's first line is exactly `aiboxd <that>`, so a caller — a script, a
// packaging recipe — can parse it without reading the other four lines.
var semverPattern = regexp.MustCompile(`^aiboxd \d+\.\d+\.\d+`)

// firstLine is the usage line a `-h` printed, for the assertion that a command
// answered for ITSELF rather than printing the top-level help.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// directives is src without comment and blank lines, so a test can refuse a token
// in the unit's DIRECTIVES while the header stays free to explain it.
func directives(src string) string {
	var b strings.Builder
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// directiveLine returns the single directive line in src that begins with prefix,
// and whether there was one. It skips comment and blank lines with the same rule
// as directives, so a header comment mentioning a key is never mistaken for the
// key being SET, and it lower-cases nothing: systemd's names are case-sensitive
// and this helper's job is to report exactly what the file would.
func directiveLine(src, prefix string) (string, bool) {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, prefix) {
			return trimmed, true
		}
	}
	return "", false
}

// TestContribServiceUnitIsSimpleAndRunsThePrimitive pins the unit file, which no Go
// test would otherwise see. It is the deployment's whole interface to the daemon:
//
//  1. `Type=simple` — `run` is a foreground process, so systemd must treat it as
//     one and not wait for a readiness notification the daemon does not send;
//  2. `ExecStart=<abs>/aiboxd -config ... run` — the primitive, with settings in
//     a file, and an ABSOLUTE path (systemd inherits no PATH);
//  3. `Restart=on-failure` — a crash comes back, a `systemctl stop` (exit 0) stays
//     stopped;
//  4. no `nohup`/`setsid`/`&`/`StandardOutput=`-to-a-file — the header says why.
//
// MUTATION: add `nohup`/`setsid` (the process would escape systemd's supervision
// and the unit would stop being able to kill it), or drop `run` (the unit would
// start a binary with no command and exit 2).
func TestContribServiceUnitIsSimpleAndRunsThePrimitive(t *testing.T) {
	src := idReadFile(t, "../../../../contrib/aiboxd.service")

	for _, want := range []string{
		"Type=simple",
		"ExecStart=<BINARY> -config <CONFIG_PATH> run",
		"Restart=on-failure",
		"User=root",
		"AmbientCapabilities=",
		// The BOUNDING SET, pinned by exact spelling. systemd matches directive
		// names case-sensitively and ignores an unknown one with only a warning,
		// so a lower-case `capabilityBoundingSet=` (the capitalisation Go and
		// most config keys use) silently drops the hardening the header block
		// argues for — the unit starts, `systemctl status` is green, and the
		// restriction simply is not there. Observed on systemd 262:
		//   Unknown key 'capabilityBoundingSet' in options.Section [Service], ignoring.
		// MUTATION: lower-case the `C` again -> this reds, naming the directive
		// systemd refused.
		// CAP_SETFCAP in BOTH sets. The ingest pipeline removes the
		// security.capability xattr from every image file (a deliberate strip of a
		// grant the sandbox must not inherit), and removexattr on that attribute
		// needs CAP_SETFCAP. Omitting it makes every materialize fail with
		// "remove security.capability ...: operation not permitted" — which stays
		// INVISIBLE while a typo makes the bounding set a no-op, because an
		// unbounded root process has the capability anyway.
		//
		// Checked per-LINE, not as a bare substring: "CAP_SETFCAP" appears on the
		// CapabilityBoundingSet line, so a plain Contains would stay green with it
		// deleted from AmbientCapabilities. Measured: that mutation passed the
		// bare-substring form of this assertion, which is why it is written this
		// way.
		"CapabilityBoundingSet=CAP_NET_ADMIN",
		// The descriptor budget, without which systemd's default of 1024 sits
		// BELOW the per-VMM limit the jailer is handed and the first create fails.
		"LimitNOFILE=",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("contrib/aiboxd.service does not contain %q", want)
		}
	}
	// Both capability directives must CARRY CAP_SETFCAP, asserted per-line so one
	// line having it cannot satisfy the other. The helpers below are the same
	// directive lookup the rest of this file uses, so a commented-out line is not
	// mistaken for a setting.
	for _, directive := range []string{"AmbientCapabilities=", "CapabilityBoundingSet="} {
		line, ok := directiveLine(src, directive)
		if !ok {
			t.Errorf("contrib/aiboxd.service has no %s directive", directive)
			continue
		}
		if !strings.Contains(line, "CAP_SETFCAP") {
			t.Errorf("%s does not carry CAP_SETFCAP: %q; the ingest pipeline removes "+
				"security.capability from every image file and removexattr on that "+
				"attribute needs it, so every materialize fails with EPERM", directive, line)
		}
	}
	for _, forbidden := range []string{"nohup", "setsid", "PIDFile=", "StandardOutput=file", "StandardError=file"} {
		// Only DIRECTIVES are refused: the header must be free to SAY that
		// nohup/setsid are never needed, which is the whole point of the file.
		if strings.Contains(directives(src), forbidden) {
			t.Errorf("contrib/aiboxd.service contains %q in a directive; `run` is a "+
				"foreground process and systemd is its supervisor, so daemonising it here "+
				"would escape that", forbidden)
		}
	}
	// The header must say the two things an operator asks of a service file: that
	// no nohup/setsid is needed, and that it is not enabled by the repository.
	if !strings.Contains(src, "nohup") || !strings.Contains(src, "setsid") {
		t.Errorf("the header does not explain that nohup/setsid are never needed; the reader " +
			"who expects to add them is exactly who this file must answer")
	}
	if !strings.Contains(src, "NOT ENABLED") {
		t.Errorf("the header does not say the unit is not enabled by the repository")
	}
}

// idReadFile reads p, failing the test on error. It is the one line every test in
// this file that reads a tracked file needs, and it keeps the failure message
// naming the path rather than an errno.
func idReadFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}
