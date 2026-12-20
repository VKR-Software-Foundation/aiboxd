package backend

import (
	"aiboxd/internal/delivery/cli/options"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// realFlagSet parses a flag line into the options.Options registerFlags returned,
// failing the test on a parse error so an assertion is about validate and the
// wiring and not about argv.
//
// It runs the SAME post-parse resolution options.ResolveConfig runs (resolveDefaultAssets),
// because that is where a default asset path stops being root-relative
// (assetroot.go). A helper that only parsed would assert against values the
// binary never sees.
func realFlagSet(t *testing.T, args ...string) *options.Options {
	t.Helper()
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("Parse(%v): %v", args, err)
	}
	if err := o.ResolveDefaultAssets(); err != nil {
		t.Fatalf("resolveDefaultAssets(%v): %v", args, err)
	}
	return o
}

// TestBackendRealRequiresAssets: -backend=real with a missing asset fails
// startup and names the missing one.
//
// The failure has to NAME the path because that is the operator's whole
// diagnosis: a real backend that started with a wrong -kernel would fail on the
// first boot, inside the jailer's stderr, where the missing file is a
// chroot-relative "/vmlinux" and nothing says which flag produced it.
//
// The table walks each required flag; for each, the asset is pointed at a path
// that does not exist and the error must carry both the flag name and the path.
// A final case checks an EMPTY value, which is the -chroot-base/-cache-dir
// default and must fail as "empty" rather than as a stat of "".
//
// -netns-dir is NOT in this table, deliberately: it is a DIRECTORY the daemon
// creates when it can (ensureNetNSDir), not a file the daemon must be handed. The
// row that used to be here asserted the opposite, and it was wrong — a first run on
// a clean host has no /var/run/netns, and refusing to boot there is the bug this
// change fixes. TestEnsureNetNSDir* is the replacement contract.
func TestBackendRealRequiresAssets(t *testing.T) {
	dir := t.TempDir()
	existing := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
		return p
	}

	// A fully valid real configuration, which each case then breaks once.
	base := func() []string {
		return []string{
			"-backend=real",
			"-jailer=" + existing("jailer"),
			"-firecracker=" + existing("firecracker"),
			"-kernel=" + existing("vmlinux"),
			"-rootfs=" + existing("rootfs.erofs"),
			"-chroot-base=" + dir,
			"-cache-dir=" + dir,
			"-netns-dir=" + dir,
		}
	}

	// The healthy case first: if this fails, every case below would pass for
	// the wrong reason.
	ok := realFlagSet(t, base()...)
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid real flags rejected: %v", err)
	}
	if err := ok.RealAssets(); err != nil {
		t.Fatalf("valid real assets rejected: %v", err)
	}

	missing := filepath.Join(dir, "definitely-not-here")

	cases := []struct {
		name    string
		flag    string
		value   string // "" means "remove the flag entirely"
		remove  string // when non-empty, the flag to drop from base
		dropped bool
	}{
		{name: "missing jailer", flag: "-jailer", value: "-jailer=" + missing, remove: "-jailer"},
		{name: "missing firecracker", flag: "-firecracker", value: "-firecracker=" + missing, remove: "-firecracker"},
		{name: "missing kernel", flag: "-kernel", value: "-kernel=" + missing, remove: "-kernel"},
		{name: "missing rootfs", flag: "-rootfs", value: "-rootfs=" + missing, remove: "-rootfs"},
		{name: "missing chroot base", flag: "-chroot-base", value: "-chroot-base=" + missing, remove: "-chroot-base"},
		{name: "missing cache dir", flag: "-cache-dir", value: "-cache-dir=" + missing, remove: "-cache-dir"},
		{name: "empty chroot base", flag: "-chroot-base", value: "-chroot-base=", remove: "-chroot-base"},
		{name: "empty cache dir", flag: "-cache-dir", value: "-cache-dir=", remove: "-cache-dir"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			for _, a := range base() {
				if strings.HasPrefix(a, tc.remove+"=") {
					continue // the per-case value replaces it
				}
				args = append(args, a)
			}
			args = append(args, tc.value)

			o := realFlagSet(t, args...)
			if err := o.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			err := o.RealAssets()
			if err == nil {
				t.Fatalf("-backend=real accepted %s without a usable asset; it must fail startup, "+
					"not fall back to the fake", tc.flag)
			}
			if !strings.Contains(err.Error(), tc.flag) {
				t.Errorf("error %q does not name %s", err, tc.flag)
			}
			// A non-empty bad path must appear in the message; an empty one is
			// reported as empty by name.
			if tc.value != tc.flag+"=" && !strings.Contains(err.Error(), missing) {
				t.Errorf("error %q does not name the missing path %q", err, missing)
			}
		})
	}
}

// TestRequireAssetErrorNamesAbsolutePath: the missing-asset error must carry the
// ABSOLUTE path that was actually stat-ed, not a relative string, so the
// operator reads the one directory the check looked in.
//
// The relative OPERAND is still possible — an operator's own relative flag or
// config value is options.ResolveConfig against the working directory by contract — and the
// error has to show what that resolution was. What is no longer possible is a
// DEFAULTED asset being relative at all: that is
// TestAssetDefaultsResolveAgainstTheAssetRootNotTheCWD, and it is why the
// message no longer has to explain a working directory for the defaults.
//
// The assertion is on filepath.IsAbs of the path inside the message and on it
// matching what os.Stat would have options.ResolveConfig, so a future refactor that formats
// the raw value fails here rather than in the operator's terminal.
func TestRequireAssetErrorNamesAbsolutePath(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}

	// Deliberately relative for this operand, and deliberately not existing: a
	// relative flag value is the operator's own value, options.ResolveConfig against the
	// working directory.
	rel := filepath.Join("assets", "kata", "definitely-not-here")
	want := filepath.Join(cwd, rel)
	if filepath.IsAbs(rel) {
		t.Fatalf("test precondition: %q is absolute, it must be relative", rel)
	}

	err = options.RequireAsset("-kernel", rel)
	if err == nil {
		t.Fatalf("options.RequireAsset(%q) returned nil for a path that does not exist", rel)
	}
	msg := err.Error()

	if !strings.Contains(msg, want) {
		t.Errorf("error %q does not contain the absolute path %q; the operator cannot tell "+
			"which directory the relative value was options.ResolveConfig against", msg, want)
	}
	if !strings.Contains(msg, "-"+options.AssetsDirFlagName()) {
		t.Errorf("error %q does not say how to set the asset root (-%s); a path that only "+
			"names a file leaves a defaulted asset unfixable", msg, options.AssetsDirFlagName())
	}
}

// TestBackendRealValidationIsIndependentOfTheFake asserts that -backend=fake
// never requires any asset: the default path must not start stat-ing the demo
// tree, or a bare `./aiboxd -http ...` would begin failing on hosts that have
// none of it — which is exactly the conformance host.
func TestBackendFakeRequiresNoAssets(t *testing.T) {
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatalf("Parse(nil): %v", err)
	}
	if err := o.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	// realAssets is not consulted for fake; the wiring function decides by
	// backend, and this records the requirement in a test.
	if o.Backend() != options.BackendFake {
		t.Fatalf("backend = %q, want %q", o.Backend(), options.BackendFake)
	}
}
