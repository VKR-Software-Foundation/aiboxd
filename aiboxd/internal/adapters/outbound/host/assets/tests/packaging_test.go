package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// TestPackagingManifestMatchesFetchPins is the drift guard between the
// packaging manifest and the fetch package's pins. The manifest is what a
// packager or vendor audit reads; if it disagrees with fetch/model.go, one of
// the two is lying about which bytes the daemon expects.
//
// Mutation that makes it red: editing a hash or version in fetch/model.go
// without updating packaging/assets.sha256 (or vice versa).
func TestPackagingManifestMatchesFetchPins(t *testing.T) {
	text := readRepoFile(t, "packaging/assets.sha256")

	got := map[string]string{}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("manifest line %q: want '<sha256>  <name>'", raw)
		}
		name := fields[1]
		if _, dup := got[name]; dup {
			t.Fatalf("duplicate manifest entry %q", name)
		}
		got[name] = fields[0]
	}

	want := map[string]string{
		"firecracker-v" + fetch.FirecrackerVersion + "-x86_64.tgz": fetch.FirecrackerTarballSHA256,
		"firecracker-v" + fetch.FirecrackerVersion + "-x86_64":     fetch.FirecrackerSHA256,
		"jailer-v" + fetch.FirecrackerVersion + "-x86_64":          fetch.JailerSHA256,
		"kata-static-" + fetch.KataVersion + "-amd64.tar.zst":      fetch.KataTarballSHA256,
		fetch.KataKernelName: fetch.KataVmlinuxSHA256,
		"p1.erofs":           fetch.KataErofsSHA256,
	}
	if len(got) != len(want) {
		t.Errorf("manifest has %d entries, want %d: %v", len(got), len(want), got)
	}
	for name, pin := range want {
		if got[name] != pin {
			t.Errorf("manifest %s = %q, want fetch pin %q", name, got[name], pin)
		}
	}
	if !strings.Contains(text, "TOFU") {
		t.Error("manifest does not mark the Kata hashes TOFU")
	}
}

// TestPackagingScaffoldingCoversBuildAndRuntimeDeps pins the packaging
// templates: the runtime commands the daemon invokes (iproute2, iptables/nft,
// procps, coreutils, e2fsprogs >= 1.43.3, systemd), the amd64-only asset arch,
// and build-time (not post-install) asset fetching.
//
// Mutation that makes it red: dropping a runtime dependency, claiming another
// architecture, or moving the asset fetch into a post-install hook.
func TestPackagingScaffoldingCoversBuildAndRuntimeDeps(t *testing.T) {
	for _, rel := range []string{
		"packaging/README.md",
		"packaging/assets.sha256",
		"packaging/arch/PKGBUILD",
		"packaging/debian/control",
		"packaging/debian/rules",
		"packaging/debian/changelog",
		"packaging/debian/copyright",
		"packaging/debian/source/format",
	} {
		if strings.TrimSpace(readRepoFile(t, rel)) == "" {
			t.Errorf("%s is empty", rel)
		}
	}

	pkgbuild := readRepoFile(t, "packaging/arch/PKGBUILD")
	for _, want := range []string{
		"pkgname=aiboxd",
		"arch=('x86_64')",
		"iproute2", "iptables", "nftables", "procps-ng", "coreutils",
		"e2fsprogs>=1.43.3", "systemd",
		"assets fetch",
	} {
		if !strings.Contains(pkgbuild, want) {
			t.Errorf("PKGBUILD does not mention %q", want)
		}
	}

	control := readRepoFile(t, "packaging/debian/control")
	for _, want := range []string{
		"Package: aiboxd",
		"Architecture: amd64",
		"Depends:",
		"iproute2", "iptables", "nftables", "procps", "coreutils",
		"e2fsprogs (>= 1.43.3)", "systemd",
	} {
		if !strings.Contains(control, want) {
			t.Errorf("debian/control does not mention %q", want)
		}
	}

	rules := readRepoFile(t, "packaging/debian/rules")
	for _, want := range []string{"assets fetch", "-prefix /usr", "-destdir"} {
		if !strings.Contains(rules, want) {
			t.Errorf("debian/rules does not mention %q", want)
		}
	}

	readme := readRepoFile(t, "packaging/README.md")
	for _, want := range []string{"amd64", "x86_64", "TOFU"} {
		if !strings.Contains(readme, want) {
			t.Errorf("packaging/README.md does not mention %q", want)
		}
	}
}

// firstLineWith returns the first line whose trimmed form starts with prefix.
func firstLineWith(text, prefix string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			return line
		}
	}
	return ""
}

// emailIn extracts the angle-bracketed address from a metadata line and fails
// if the line carries no address at all.
func emailIn(t *testing.T, where, line string) string {
	t.Helper()
	start := strings.Index(line, "<")
	end := strings.Index(line, ">")
	if start < 0 || end < start+2 {
		t.Fatalf("%s: no <email> in %q", where, line)
	}
	email := strings.TrimSpace(line[start+1 : end])
	if !strings.Contains(email, "@") {
		t.Fatalf("%s: %q is not an email address", where, email)
	}
	return email
}

// bashArray reads a `name=( ... )` array from a bash file, one element per
// line, stripping the surrounding quotes.
func bashArray(t *testing.T, where, text, name string) []string {
	t.Helper()
	start := strings.Index(text, name+"=(")
	if start < 0 {
		t.Fatalf("%s: no %s=(...) array", where, name)
	}
	rest := text[start+len(name)+2:]
	end := strings.Index(rest, ")")
	if end < 0 {
		t.Fatalf("%s: %s array is not closed", where, name)
	}
	var out []string
	for _, raw := range strings.Split(rest[:end], "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, strings.Trim(line, `"'`))
	}
	return out
}

// TestPackagingDebianMetadataIsComplete pins the Debian source-package
// metadata that dpkg-buildpackage requires beyond control and rules: the
// changelog, a machine-readable copyright, and a source format. The copyright
// file must cover the Apache-2.0 vendored kata protocol bindings separately,
// as NOTICE states they are not under the project's AGPL-3.0-only grant.
//
// Mutation that makes it red: deleting changelog/copyright/source/format, or
// dropping the maintainer email or Apache-2.0 stanza from copyright.
func TestPackagingDebianMetadataIsComplete(t *testing.T) {
	for _, rel := range []string{
		"packaging/debian/changelog",
		"packaging/debian/copyright",
		"packaging/debian/source/format",
	} {
		if strings.TrimSpace(readRepoFile(t, rel)) == "" {
			t.Errorf("%s is empty", rel)
		}
	}

	control := readRepoFile(t, "packaging/debian/control")
	for _, want := range []string{
		"Maintainer: VKR Foundation LLC <",
		"Build-Depends: debhelper-compat (= 13), golang-go",
		"Rules-Requires-Root: no",
		"Architecture: amd64",
	} {
		if !strings.Contains(control, want) {
			t.Errorf("debian/control does not contain %q", want)
		}
	}

	format := strings.TrimSpace(readRepoFile(t, "packaging/debian/source/format"))
	if format != "3.0 (quilt)" {
		t.Errorf("debian/source/format = %q, want %q", format, "3.0 (quilt)")
	}

	changelog := readRepoFile(t, "packaging/debian/changelog")
	first := strings.SplitN(changelog, "\n", 2)[0]
	if !strings.HasPrefix(first, "aiboxd (") || !strings.Contains(first, ") unstable; urgency=medium") {
		t.Errorf("debian/changelog first line = %q, want `aiboxd (<version>) unstable; urgency=medium`", first)
	}
	if firstLineWith(changelog, "-- VKR Foundation LLC <") == "" {
		t.Error("debian/changelog has no ` -- VKR Foundation LLC <email>  <date>` trailer")
	}

	copyright := readRepoFile(t, "packaging/debian/copyright")
	for _, want := range []string{
		"Format: https://www.debian.org/doc/packaging-manuals/copyright-format/1.0/",
		"Upstream-Name: aiboxd",
		"Upstream-Contact: VKR Foundation LLC <",
		"Files: *",
		"Copyright: 2026 VKR Foundation LLC",
		"License: AGPL-3.0-only",
		"/usr/share/common-licenses/AGPL-3",
		"License: Apache-2.0",
	} {
		if !strings.Contains(copyright, want) {
			t.Errorf("debian/copyright does not contain %q", want)
		}
	}

	// The Source: field must be a URL, but its value is the published origin and
	// is not pinned here: pinning it would freeze a host into the package and
	// re-assert it on every edit. What is checked is that it is an https URL.
	if line := firstLineWith(copyright, "Source: "); line == "" {
		t.Error("debian/copyright has no `Source:` field")
	} else if !strings.Contains(line, "Source: https://") {
		t.Errorf("debian/copyright `Source:` is not an https URL: %q", line)
	}

	rules := readRepoFile(t, "packaging/debian/rules")
	for _, want := range []string{"override_dh_auto_test:", "GOTOOLCHAIN=local"} {
		if !strings.Contains(rules, want) {
			t.Errorf("debian/rules does not contain %q", want)
		}
	}
}

// TestPackagingMaintainerContactIsConsistent requires one real contact address
// across every packaging surface: control's Maintainer, the changelog trailer,
// copyright's Upstream-Contact and PKGBUILD's Maintainer comment. A package
// whose metadata disagrees about who maintains it has no contact to reach.
//
// Mutation that makes it red: removing <email> from any one of the four, or
// letting one of them drift to a different address.
func TestPackagingMaintainerContactIsConsistent(t *testing.T) {
	controlLine := firstLineWith(readRepoFile(t, "packaging/debian/control"), "Maintainer:")
	if controlLine == "" {
		t.Fatal("debian/control has no Maintainer: line")
	}
	want := emailIn(t, "debian/control Maintainer", controlLine)

	checks := []struct {
		file   string
		prefix string
	}{
		{"packaging/debian/changelog", "-- VKR Foundation LLC"},
		{"packaging/debian/copyright", "Upstream-Contact:"},
		{"packaging/arch/PKGBUILD", "# Maintainer:"},
	}
	for _, c := range checks {
		line := firstLineWith(readRepoFile(t, c.file), c.prefix)
		if line == "" {
			t.Errorf("%s has no line starting %q", c.file, c.prefix)
			continue
		}
		if got := emailIn(t, c.file+" "+c.prefix, line); got != want {
			t.Errorf("%s email = %q, want debian/control's %q", c.file, got, want)
		}
	}
}

// TestPackagingPinsUpstreamAssetArchives pins the Arch source array to the
// upstream release URLs from fetch/model.go and the archive checksums from the
// same package. Only the git source is allowed to carry SKIP; the Firecracker
// tarball and Kata archive must be hash-pinned so makepkg verifies them and
// `aiboxd assets fetch` can extract them offline.
//
// Mutation that makes it red: reverting sha256sums to ('SKIP'), dropping one
// of the archive hashes, or changing a URL so it no longer matches fetch.
func TestPackagingPinsUpstreamAssetArchives(t *testing.T) {
	pkgbuild := readRepoFile(t, "packaging/arch/PKGBUILD")

	fcURL := "https://github.com/firecracker-microvm/firecracker/releases/download/v" +
		fetch.FirecrackerVersion + "/firecracker-v" + fetch.FirecrackerVersion + "-x86_64.tgz"
	kataURL := "https://github.com/kata-containers/kata-containers/releases/download/" +
		fetch.KataVersion + "/kata-static-" + fetch.KataVersion + "-amd64.tar.zst"

	sources := bashArray(t, "PKGBUILD", pkgbuild, "source")
	sums := bashArray(t, "PKGBUILD", pkgbuild, "sha256sums")
	if len(sources) != len(sums) {
		t.Fatalf("PKGBUILD has %d sources and %d sha256sums; makepkg requires one per source", len(sources), len(sums))
	}

	seen := map[string]string{}
	skips := 0
	for i := range sources {
		seen[sources[i]] = sums[i]
		if sums[i] == "SKIP" {
			skips++
			if !strings.HasPrefix(sources[i], "git+") {
				t.Errorf("PKGBUILD source %q is SKIP but is not a VCS (git+) source", sources[i])
			}
		}
	}
	if skips != 1 {
		t.Errorf("PKGBUILD has %d SKIP entries, want exactly 1 (the git source)", skips)
	}
	for url, want := range map[string]string{
		fcURL:   fetch.FirecrackerTarballSHA256,
		kataURL: fetch.KataTarballSHA256,
	} {
		got, ok := seen[url]
		if !ok {
			t.Errorf("PKGBUILD source array does not list %s", url)
			continue
		}
		if got != want {
			t.Errorf("PKGBUILD sha256 for %s = %q, want fetch pin %q", url, got, want)
		}
	}
	if strings.Contains(pkgbuild, "sha256sums=('SKIP')") {
		t.Error("PKGBUILD still has sha256sums=('SKIP') for a non-VCS source")
	}
}

// hardcodedVersion reports whether want appears as a written-down literal in
// code, optionally quoted, and returns the offending line or "". Comparing
// against the version the file actually holds is what makes this precise: a
// pattern for any x.y.z would also match a pinned toolchain (Go 1.27.5,
// Node 22.19.0, Firecracker 1.17.0), and grading those as "a second copy of the
// release version" is the test being wrong, not the file.
func hardcodedVersion(code, want string) string {
	re := regexp.MustCompile(`(?:\A|[^0-9.])` + regexp.QuoteMeta(want) + `(?:\z|[^0-9.])`)
	for _, line := range strings.Split(code, "\n") {
		if re.MatchString(line) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// versionFileRel is the ONE place the release version is written. Every other
// surface derives it from here, so this test's job is to prove each of them
// still does rather than to compare a pile of literals.
const versionFileRel = "aiboxd/internal/adapters/inbound/cli/versioncmd/VERSION"

// versionFile returns the VERSION file's contents, trimmed. It fails the test
// when the file is absent, padded oddly or not a bare version, because every
// other check compares against what it returns.
func versionFile(t *testing.T) string {
	t.Helper()
	raw := readRepoFile(t, versionFileRel)
	got := strings.TrimSpace(raw)
	if got == "" {
		t.Fatalf("%s is empty; it is the single source of the release version", versionFileRel)
	}
	if got != raw[:len(raw)-1] || !strings.HasSuffix(raw, "\n") {
		t.Errorf("%s = %q, want exactly the version and one newline", versionFileRel, raw)
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(got) {
		t.Errorf("%s = %q, want a bare x.y.z with no prefix or suffix", versionFileRel, got)
	}
	return got
}

// nonCommentLines returns a file's lines with comments, labels and blanks
// dropped, so a code-shaped assertion cannot pass on the paragraph that
// explains it.
func nonCommentLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// TestPackagingVersionsStayInSync proves the version has ONE source: the
// versioncmd/VERSION file. The Go binary embeds it, the Makefile, debian/rules
// and PKGBUILD derive it from the same file, and the changelog's upstream
// version must name it. The Debian revision and 3.0 (quilt) stay coherent.
//
// Mutation that makes it red: editing VERSION without adding a changelog entry,
// re-hardcoding the version in the Makefile, rules or PKGBUILD, writing a
// literal fallback back into version.go, or switching source/format without
// fixing the changelog version.
func TestPackagingVersionsStayInSync(t *testing.T) {
	want := versionFile(t)

	changelog := readRepoFile(t, "packaging/debian/changelog")
	first := strings.SplitN(changelog, "\n", 2)[0]
	open := strings.Index(first, "(")
	closeIdx := strings.Index(first, ")")
	if open < 0 || closeIdx <= open {
		t.Fatalf("debian/changelog first line %q has no (version)", first)
	}
	debianVersion := first[open+1 : closeIdx]
	upstream := debianVersion
	if dash := strings.LastIndex(debianVersion, "-"); dash > 0 {
		upstream = debianVersion[:dash]
	}
	if upstream != want {
		t.Errorf("debian/changelog upstream version = %q, want %q from %s", upstream, want, versionFileRel)
	}

	// Each packaging surface must NAME the VERSION file, not a version. A
	// derived value reads the file; a copied one is a number in the text. Each
	// writes the path from where it runs, so the check is on the suffix, not on
	// one blessed prefix: the Makefile prefixes it with $(AIBOXD_DIR), a Debian
	// tree spells it from its own root.
	suffix := "internal/adapters/inbound/cli/versioncmd/VERSION"
	for _, c := range []struct{ file, why string }{
		{"Makefile", "the Makefile"},
		{"packaging/debian/rules", "debian/rules"},
		{"packaging/arch/PKGBUILD", "PKGBUILD"},
	} {
		code := strings.Join(nonCommentLines(readRepoFile(t, c.file)), "\n")
		if !strings.Contains(code, suffix) {
			t.Errorf("%s does not read %q, so it carries a second copy of the version", c.why, suffix)
		}
		if line := hardcodedVersion(code, want); line != "" {
			t.Errorf("%s writes the release version down instead of deriving it from the VERSION file:\n%s",
				c.why, line)
		}
	}

	// version.go must EMBED the file. A literal in its place is the drift this
	// change removes; there is no fallback any more.
	versionGo := readRepoFile(t, "aiboxd/internal/adapters/inbound/cli/versioncmd/version.go")
	code := strings.Join(nonCommentLines(versionGo), "\n")
	if !strings.Contains(code, "//go:embed VERSION") {
		t.Error("version.go does not embed VERSION; a plain `go build` would then report nothing")
	}
	if !strings.Contains(code, "strings.TrimSpace(versionFile)") {
		t.Error("version.go does not build Version from the embedded file")
	}
	if line := hardcodedVersion(code, want); line != "" {
		t.Errorf("version.go still carries the literal version; the embedded file is the only source:\n%s", line)
	}

	format := strings.TrimSpace(readRepoFile(t, "packaging/debian/source/format"))
	hasRevision := strings.Contains(debianVersion, "-")
	switch format {
	case "3.0 (quilt)":
		if !hasRevision {
			t.Errorf("debian/source/format is 3.0 (quilt) but changelog version %q has no Debian revision", debianVersion)
		}
	case "3.0 (native)":
		if hasRevision {
			t.Errorf("debian/source/format is 3.0 (native) but changelog version %q has a Debian revision", debianVersion)
		}
	default:
		t.Errorf("debian/source/format = %q, want 3.0 (quilt) or 3.0 (native)", format)
	}
}

// TestPackagingRulesExecutableAndNoPostInstallHooks enforces the packaging
// contract: debian/rules is executable so dpkg-buildpackage can run it, no
// maintainer script or Arch hook exists, and assets are fetched only in the
// build phase (never in package() or a post-install hook).
//
// Mutation that makes it red: chmod -x debian/rules, adding a postinst, or
// moving `assets fetch` into package() or a post_install hook.
func TestPackagingRulesExecutableAndNoPostInstallHooks(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	fi, err := os.Stat(filepath.Join(root, "packaging", "debian", "rules"))
	if err != nil {
		t.Fatalf("stat debian/rules: %v", err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Errorf("packaging/debian/rules mode = %v, want executable (dpkg-buildpackage runs it directly)", fi.Mode().Perm())
	}

	for _, rel := range []string{
		"packaging/debian/postinst",
		"packaging/debian/preinst",
		"packaging/debian/prerm",
		"packaging/debian/postrm",
		"packaging/debian/aiboxd.postinst",
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s exists: asset fetching belongs at build time, not in a maintainer script", rel)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", rel, err)
		}
	}

	pkgbuild := readRepoFile(t, "packaging/arch/PKGBUILD")
	for _, hook := range []string{"post_install", "pre_install", "post_upgrade", "pre_upgrade", "post_remove", "pre_remove"} {
		if strings.Contains(pkgbuild, hook) {
			t.Errorf("PKGBUILD defines %s; Arch hooks run around install and must not fetch assets", hook)
		}
	}
	buildIdx := strings.Index(pkgbuild, "\nbuild() {")
	pkgIdx := strings.Index(pkgbuild, "\npackage() {")
	if buildIdx < 0 || pkgIdx < 0 {
		t.Fatalf("PKGBUILD missing build() or package(): build=%d package=%d", buildIdx, pkgIdx)
	}
	if !strings.Contains(pkgbuild[buildIdx:pkgIdx], "assets fetch") {
		t.Error("PKGBUILD build() does not run `assets fetch`")
	}
	if strings.Contains(pkgbuild[pkgIdx:], "assets fetch") {
		t.Error("PKGBUILD package() runs `assets fetch`; fetch belongs in build()")
	}

	// Scan only non-comment lines of debian/rules: a comment explaining that
	// fetching is NOT in postinst is fine; an actual rule mentioning it is not.
	var ruleLines []string
	for _, line := range strings.Split(readRepoFile(t, "packaging/debian/rules"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		ruleLines = append(ruleLines, line)
	}
	rulesCode := strings.Join(ruleLines, "\n")
	for _, forbidden := range []string{"postinst", "post-install", "curl ", "wget "} {
		if strings.Contains(rulesCode, forbidden) {
			t.Errorf("debian/rules code mentions %q; the package must not fetch in a maintainer script", forbidden)
		}
	}
}

// TestPKGBUILDFailsWhenTheVersionFileIsUnreadable is the behavioural half of the
// pkgver guard. `error "..."` is makepkg's helper and NOT a bash builtin: sourced
// by bash (which is what a reviewer or a test does to inspect the metadata), it
// prints "command not found", the parse CONTINUES, and pkgver is empty — so the
// package would be built from `#tag=v` and named "aiboxd-". The guard must abort
// the parse with a non-zero status instead.
//
// The PKGBUILD is sourced, never run through makepkg: the test exercises the
// parse-time half only, which is the part that can be checked without a build.
func TestPKGBUILDFailsWhenTheVersionFileIsUnreadable(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed; the PKGBUILD cannot be sourced")
	}
	pkgbuild := readRepoFile(t, "packaging/arch/PKGBUILD")

	for _, tc := range []struct {
		name    string
		version string
		absent  bool
	}{
		{name: "empty", version: ""},
		{name: "absent", absent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The temp tree mirrors packaging/arch/ inside a checkout, so the
			// PKGBUILD's own ${startdir}/../.. walk resolves unchanged.
			//
			// t.TempDir() on macOS and some runners hands back a path under
			// /var that is a symlink to /private/var, and $PWD there is the
			// LOGICAL path, so ../.. walks a directory that does not exist. The
			// resolved path is what the shell must start from.
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatalf("resolve temp dir: %v", err)
			}
			archDir := filepath.Join(base, "packaging", "arch")
			if err := os.MkdirAll(archDir, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", archDir, err)
			}
			if err := os.WriteFile(filepath.Join(archDir, "PKGBUILD"), []byte(pkgbuild), 0o644); err != nil {
				t.Fatalf("write temp PKGBUILD: %v", err)
			}
			// versionFileRel already starts with "aiboxd/", so it is joined to
			// base directly; prefixing it with "aiboxd" again produced
			// base/aiboxd/aiboxd/... and the PKGBUILD correctly failed to read it.
			vf := filepath.Join(base, filepath.FromSlash(versionFileRel))
			if err := os.MkdirAll(filepath.Dir(vf), 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", filepath.Dir(vf), err)
			}
			if !tc.absent {
				if err := os.WriteFile(vf, []byte(tc.version), 0o644); err != nil {
					t.Fatalf("write %s: %v", vf, err)
				}
			}

			// startdir is PASSED IN, not read from $PWD: `bash -c` does not
			// re-initialise PWD from the process's cwd, so $PWD would name the
			// directory this test binary was started in.
			cmd := exec.Command(bash, "-c", `startdir=$1; source "$startdir/PKGBUILD"`, "bash", archDir)
			cmd.Dir = archDir
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("sourcing the PKGBUILD with an %s VERSION exited 0; "+
					"the parse must abort\n%s", tc.name, out)
			}
			if strings.Contains(string(out), "command not found") {
				t.Errorf("the guard calls a command that does not exist:\n%s", out)
			}
			if !strings.Contains(string(out), "release version") {
				t.Errorf("the failure does not name the release version file:\n%s", out)
			}
		})
	}
}

// TestPKGBUILDRejectsRelocation is the documentation-truth guard: the pkgver
// line walks ${startdir}/../.. into the checkout, so a copy of the PKGBUILD
// placed anywhere else silently reads the wrong path. The old comment said both
// "run makepkg from packaging/arch/" and "or copy this file beside the source
// tree", which contradict each other; the file must say the one true thing and
// must not claim the copy is supported.
func TestPKGBUILDRejectsRelocation(t *testing.T) {
	pkgver := firstLineWith(readRepoFile(t, "packaging/arch/PKGBUILD"), "pkgver=$(")
	if pkgver == "" {
		t.Fatal("PKGBUILD has no parse-time pkgver=$(...) line")
	}
	if !strings.Contains(pkgver, "${startdir}/../../"+versionFileRel) {
		t.Errorf("pkgver line does not read the checkout through ${startdir}/../..:\n%s", pkgver)
	}
	code := strings.Join(nonCommentLines(readRepoFile(t, "packaging/arch/PKGBUILD")), "\n")
	if strings.Contains(code, "error ") || strings.Contains(code, "\terror\t") {
		t.Error("PKGBUILD still calls the makepkg-only `error` helper; bash has no such command")
	}
	// These two sentences contradicted each other: the path cannot both be
	// relative to packaging/arch/ and work from a copy elsewhere.
	for _, rel := range []string{"packaging/arch/PKGBUILD", "packaging/README.md"} {
		text := strings.ToLower(readRepoFile(t, rel))
		for _, claim := range []string{"copy this file beside", "copy the file beside"} {
			if strings.Contains(text, claim) {
				t.Errorf("%s still claims a relocated copy works (%q); "+
					"the pkgver path is relative to packaging/arch/ and a copy breaks it", rel, claim)
			}
		}
	}
}
