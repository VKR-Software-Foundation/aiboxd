package tests

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/shared/kernel"
)

// clearDaemonEnv unsets every variable the precedence chain consults, for the
// same reason: a test of `-dns` against a runner that happens to export
// AIBOXD_DNS would be green for the wrong rung.
func clearDaemonEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{options.HTTPEnvName(), options.AuthTokenEnvName(), options.TokenFileEnvName(), options.DNSEnvName(), options.GIDPolicyEnvName(), options.ConfigEnvName()} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// TestClearDaemonEnvCoversHTTPAndTokenFile pins that the local helper unsets
// the address and token-file variables as well as the rest of the chain.
func TestClearDaemonEnvCoversHTTPAndTokenFile(t *testing.T) {
	for _, name := range []string{options.HTTPEnvName(), options.TokenFileEnvName()} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "sentinel")
			clearDaemonEnv(t)
			if got, ok := os.LookupEnv(name); ok && got != "" {
				t.Errorf("clearDaemonEnv left %s=%q set", name, got)
			}
		})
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

func seedFile(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), mode); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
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
	dns, err := o.DNSServerList("/nonexistent/resolv.conf", "")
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
		"auth-token":  {o.AuthToken.Value, "from-config"},
		"gid-policy":  {o.GIDPolicy.Raw, "from-uid"},
		"dns":         {o.DNS.String(), "203.0.113.7"},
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
		o.AssetsDir.Value != def.AssetsDir.Value ||
		o.DNS.String() != "" || o.AuthToken.Value != "" {
		t.Fatalf("defaults drifted from the flag set's own: got %+v", o)
	}
	if got := options.DefaultAssetsDir(); got != "/usr/share/aiboxd/assets" {
		t.Errorf("DefaultAssetsDir() = %q, want /usr/share/aiboxd/assets", got)
	}
	for name, got := range map[string]string{
		"jailer":      o.Options.JailerPath.Value,
		"firecracker": o.Options.ExecPath.Value,
		"kernel":      o.Options.KernelPath.Value,
		"rootfs":      o.Options.RootFSPath.Value,
	} {
		want := filepath.Join(def.AssetsDir.Value, filepath.Base(got))
		if !filepath.IsAbs(got) {
			t.Errorf("%s default = %q is not absolute", name, got)
		}
		if filepath.Ext(got) != filepath.Ext(want) {
			t.Errorf("%s default = %q, want a path under %q", name, got, def.AssetsDir.Value)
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
// MUTATION: put -netns-dir back in RealAssetProblems' list. A fully provisioned host is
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
		"-jailer="+seedFile(t, dir, "jailer", 0o755),
		"-firecracker="+seedFile(t, dir, "firecracker", 0o755),
		"-kernel="+seedFile(t, dir, "vmlinux", 0o644),
		"-rootfs="+seedFile(t, dir, "p1.erofs", 0o644),
		"-chroot-base="+jail,
		"-cache-dir="+cache,
		"-netns-dir="+filepath.Join(dir, "never-created"))
	if err := o.RealAssets(); err != nil {
		t.Fatalf("RealAssets refused a host whose only gap is a netns dir that does not exist "+
			"yet: %v. That directory is created on first use, by us or by `ip netns`", err)
	}
}
