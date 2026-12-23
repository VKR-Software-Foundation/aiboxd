package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// The `make install` target is the deployment's other half: a unit file is only
// as true as the tree the install puts beside it. This test pins the ONE defect
// class the project cares about most — a unit that points somewhere else — by
// reading the unit's own directives and checking each absolute path against the
// paths the install target names.
//
// It reads the Makefile as TEXT, deliberately: the question is what the target
// installs, and a Makefile is not importable. `make -n install` is the
// behavioural check, run by hand; this is the drift guard that catches the edit
// nobody re-ran.
func TestInstallTargetPathsAgreeWithTheUnit(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..", "..", "..")
	mk := string(readFileTest(t, filepath.Join(root, "Makefile")))
	unit := string(readFileTest(t, filepath.Join(root, "aiboxd", "contrib", "aiboxd.service")))

	// 1. The unit's ExecStart is a placeholder plus a config path and an
	//    -assets-dir. Both must be what the install target writes, or the
	//    installed unit starts a binary that is not there or reads a config that
	//    is not there.
	//
	//    THE PATHS ARE PLACEHOLDERS NOW. They used to be literal /etc/aiboxd and
	//    /usr/share/aiboxd/assets strings in the template, which meant a
	//    -configdir or -assets-prefix install wrote a unit naming somewhere
	//    else entirely. The template carries <CONFIG_PATH> and <ASSETS_DIR> and
	//    install.go fills them from the options.Options it was given, so the guard is
	//    that the placeholders exist AND that the substitution reads the options.
	exec := directiveValue(unit, "ExecStart=")
	if exec == "" {
		t.Fatal("contrib/aiboxd.service has no ExecStart= directive")
	}
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if !strings.Contains(exec, placeholder) {
			t.Fatalf("ExecStart = %q does not carry %s; install.go cannot substitute a "+
				"path it was not given a placeholder for", exec, placeholder)
		}
	}

	// 2. The three install roots the unit depends on must be DEFINED by the
	//    Makefile with defaults that put the file where the unit looks for it.
	//    A literal string match would pass on a comment; reading the variable's
	//    actual default is the thing a later edit can break.
	for _, want := range []struct{ name, want string }{
		{"PREFIX", "/usr/local"},
		{"ASSETS_PREFIX", "/usr/share/aiboxd/assets"},
		{"UNITDIR", "$(PREFIX)/lib/systemd/system"},
		{"CONFIGDIR", "/etc/aiboxd"},
	} {
		got := makeVariable(mk, want.name)
		if got == "" {
			t.Errorf("the Makefile does not define %s; the install target and "+
				"contrib/aiboxd.service then have no shared source for the path",
				want.name)
			continue
		}
		if !strings.Contains(got, want.want) {
			t.Errorf("%s = %q, want it to contain %q; contrib/aiboxd.service "+
				"looks for its config and assets under those paths", want.name, got, want.want)
		}
	}

	// 2b. The installed unit must be generated from the shipped one rather than
	//    copied, or systemd would see a literal <ABS_PATH>.
	//
	//    THE SUBSTITUTION MOVED: it used to be a node -e line in the recipe and is
	//    now in install.go and systemd/unit.go. The guard follows it rather than
	//    being dropped, because the failure it exists to stop is unchanged — a
	//    unit installed with the placeholder still in it, or with a relative path
	//    where systemd needs an absolute one. So the expectation is checked against
	//    the code that performs it, and the recipe is checked only for delegating
	//    there.
	installDir := filepath.Join("..", "..", "..", "..", "..", "..", "internal", "adapters", "outbound", "host", "install")
	installGo := string(readFileTest(t, filepath.Join(installDir, "install.go"))) +
		"\n" + string(readFileTest(t, filepath.Join(installDir, "systemd", "unit.go")))
	for _, want := range []struct{ literal, why string }{
		{"<BINARY>", "install.go no longer knows the placeholder, so it cannot dial " +
			"it out of the installed unit"},
		{`filepath.Join(opts.Prefix, "bin", "aiboxd")`, "the unit's ExecStart is not built " +
			"from the prefix and bin/aiboxd, so it may not name the binary this command installs"},
		// The two paths must come from the OPTIONS. A literal "/etc/aiboxd" or
		// "/usr/share/aiboxd/assets" written into install.go would pass every
		// other check and still produce the drift this substitution exists to
		// remove: assets installed under -assets-prefix, unit naming /usr/share.
		// The asset prefix is the RESOLVED one so a read-only default falls back
		// to <StateDir>/assets and the unit, config and tree agree.
		{`"<ASSETS_DIR>", assetsPrefix`, "the unit's " +
			"-assets-dir is not substituted from the resolved asset prefix, so a relocated " +
			"asset tree leaves the unit pointing at the default"},
		{`assetsPrefix := resolvedAssetsPrefix(opts)`, "the asset prefix is not derived from " +
			"-assets-prefix with the read-only fallback, so the unit and the copied tree can drift"},
		{`"<CONFIG_PATH>", configPath`, "the unit's -config " +
			"is not substituted from -configdir, so a relocated config leaves the unit " +
			"reading /etc/aiboxd"},
	} {
		if !strings.Contains(installGo, want.literal) {
			t.Errorf("%s", want.why)
		}
	}
	unitRecipe := strings.Join(installRecipeLines(mk), "\n")
	if !strings.Contains(unitRecipe, "install") {
		t.Error("the install recipe does not invoke the installer; the unit, config " +
			"example and assets are then never put on disk")
	}

	// 3. The install target must NOT copy the input archives. They are 1 GB, are
	//    not read by the daemon, and fetch.Plan/fetch.InputArchives in host/assets
	//    distinguish them for exactly this reason.
	for _, forbidden := range []string{
		"kata-static-",
		"rootfs-extracted",
		"assets-clean",
	} {
		for _, line := range installRecipeLines(mk) {
			if strings.Contains(line, forbidden) {
				t.Errorf("the install recipe names %q: %s\n"+
					"the archives and the extracted tree are INPUTS to aiboxd assets, "+
					"not assets the daemon reads", forbidden, strings.TrimSpace(line))
			}
		}
	}
}

// TestMakefileInjectsVersionThroughLdflags: `aiboxd version` reads
// versioncmd.Version, which is a var precisely so the build can set it with -X. Every
// build of cmd/aiboxd in the Makefile must pass the shared LDFLAGS, or one
// binary reports the fallback version while another reports VERSION.
func TestMakefileInjectsVersionThroughLdflags(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..", "..", "..")
	mk := string(readFileTest(t, filepath.Join(root, "Makefile")))

	version := makeVariable(mk, "VERSION")
	if version == "" {
		t.Fatal("the Makefile does not define VERSION")
	}
	ldflags := makeVariable(mk, "LDFLAGS")
	if !strings.Contains(ldflags, "-X aiboxd/internal/adapters/inbound/cli/versioncmd.Version=$(VERSION)") {
		t.Errorf("LDFLAGS = %q, want it to inject aiboxd/internal/adapters/inbound/cli/versioncmd.Version from $(VERSION)", ldflags)
	}
	builds := 0
	for _, line := range strings.Split(mk, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.Contains(line, "./cmd/aiboxd") || !strings.Contains(line, "build") {
			continue
		}
		builds++
		if !strings.Contains(line, `-ldflags "$(LDFLAGS)"`) {
			t.Errorf("cmd/aiboxd build line does not pass -ldflags \"$(LDFLAGS)\":\n%s", line)
		}
	}
	if builds == 0 {
		t.Fatal("found no cmd/aiboxd build line in the Makefile; the guard would pass vacuously")
	}
}

// TestInstallAssetsAreTheDaemonsDefaults pins the set of asset files the
// install target copies. It is exactly the five outputs of the host/assets plan
// (fetch.Plan), which are also the daemon's four defaults plus the
// kernel's symlink. Installing a superset ships the 1 GB archive tree to
// /usr/share; installing a subset gives a unit that cannot start.
func TestInstallAssetsAreTheDaemonsDefaults(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "..", "..", "..")
	mk := string(readFileTest(t, filepath.Join(root, "Makefile")))

	// The install target's recipe names the five outputs relative to the asset
	// tree. Naming them as a make VARIABLE list is what makes the set checkable,
	// so the test asserts on the variable's contents rather than scraping a
	// shell glob. The list is arch- and version-derived, so the test expands it
	// for both supported architectures and compares against fetch.Plan.
	vars := makeVariable(mk, "INSTALL_ASSETS")
	if vars == "" {
		t.Fatal("the Makefile has no INSTALL_ASSETS variable; the set of files " +
			"installed under the asset root is then invisible to a reader and to " +
			"this test")
	}
	uname := makeVariable(mk, "UNAME_M")
	if !strings.Contains(uname, "uname -m") {
		t.Errorf("UNAME_M = %q, want the host architecture probed with uname -m", uname)
	}
	fcSeries := makeVariable(mk, "FC_SERIES")
	if !strings.Contains(fcSeries, "FIRECRACKER_VERSION") {
		t.Errorf("FC_SERIES = %q, want it derived from FIRECRACKER_VERSION", fcSeries)
	}
	fcVersion := makeVariable(mk, "FIRECRACKER_VERSION")
	if fcVersion == "" {
		t.Fatal("the Makefile does not define FIRECRACKER_VERSION")
	}
	parts := strings.Split(fcVersion, ".")
	if len(parts) < 2 {
		t.Fatalf("FIRECRACKER_VERSION = %q has no major.minor", fcVersion)
	}
	series := parts[0] + "." + parts[1]
	for _, arch := range []struct{ goarch, fcArch string }{
		{"amd64", "x86_64"},
		{"arm64", "aarch64"},
	} {
		expanded := strings.Fields(strings.NewReplacer(
			"$(FIRECRACKER_VERSION)", fcVersion,
			"$(FC_SERIES)", series,
			"$(ASSET_ARCH)", arch.fcArch,
		).Replace(vars))
		plan := fetch.Deps{Arch: arch.goarch}.Plan("")
		if len(plan) != 5 {
			t.Fatalf("fetch.Plan(%s) returned %d assets, want 5", arch.goarch, len(plan))
		}
		want := make([]string, 0, len(plan))
		for _, a := range plan {
			want = append(want, filepath.ToSlash(a.Path))
		}
		if strings.Join(expanded, " ") != strings.Join(want, " ") {
			t.Errorf("INSTALL_ASSETS for %s = %v, want the five fetch.Plan outputs %v",
				arch.goarch, expanded, want)
		}
	}
	if strings.Contains(vars, "kata-static-") || strings.Contains(vars, "rootfs-extracted") {
		t.Errorf("INSTALL_ASSETS names an INPUT of aiboxd assets (%q); the archives and "+
			"the extracted tree are not read by the daemon", vars)
	}
	for _, token := range []string{"x86_64", "aarch64", "arm64", "amd64"} {
		if !strings.Contains(mk, token) {
			t.Errorf("the Makefile does not name %q; it must select the release spelling for both supported architectures", token)
		}
	}
}

// directiveValue returns the value of the first directive starting with prefix,
// with trailing whitespace trimmed. systemd comments are skipped because a
// header line that MENTIONS a directive is not one.
func directiveValue(src, prefix string) string {
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
		}
	}
	return ""
}

// makeVariable returns the right-hand side of a `NAME = value`, `NAME := value`
// or `NAME ?= value` assignment with line continuations JOINED, or "" when the
// name is absent. Joining matters: a multi-line list is otherwise invisible, and
// the set of installed files IS a multi-line list.
func makeVariable(mk, name string) string {
	lines := strings.Split(mk, "\n")
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `\s*[:?]?=\s*(.*)$`)
	for i, line := range lines {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		value := m[1]
		for strings.HasSuffix(value, "\\") && i+1 < len(lines) {
			i++
			value = strings.TrimSuffix(value, "\\") + " " + strings.TrimSpace(lines[i])
		}
		return value
	}
	return ""
}

// installRecipeLines returns the tab-indented lines of the install rule.
func installRecipeLines(mk string) []string {
	var (
		out    []string
		inRule bool
	)
	for _, line := range strings.Split(mk, "\n") {
		if strings.HasPrefix(line, "install:") || strings.HasPrefix(line, "uninstall:") {
			inRule = true
			continue
		}
		if !inRule {
			continue
		}
		if strings.HasPrefix(line, "\t") {
			out = append(out, line)
			continue
		}
		// A non-tab line at column 0 ends the rule; a blank or comment line
		// between recipe lines does not.
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, " ") {
			inRule = false
		}
	}
	return out
}

// readFileTest reads p, failing the test on error.
func readFileTest(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}
