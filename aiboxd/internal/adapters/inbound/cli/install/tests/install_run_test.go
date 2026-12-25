package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	inboundinstall "aiboxd/internal/adapters/inbound/cli/install"
	hostinstall "aiboxd/internal/adapters/outbound/host/install"
)

// seedStagedAssets writes every asset host/install checks into a temp tree.
// vmlinux.container is a symlink to the pinned kernel, as the fetch produces.
func seedStagedAssets(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range hostinstall.Assets {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if strings.HasSuffix(rel, "vmlinux.container") {
			continue
		}
		if err := os.WriteFile(p, []byte("asset:"+rel), 0o755); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	for _, rel := range hostinstall.Assets {
		if !strings.HasSuffix(rel, "vmlinux.container") {
			continue
		}
		p := filepath.Join(root, rel)
		if err := os.Symlink("vmlinux-6.18.62-211", p); err != nil {
			t.Fatalf("symlink %s: %v", rel, err)
		}
	}
	return root
}

// TestInstallRunDefaultsBinaryToRunningExecutable: with no -binary and no
// checkout, the staged installer takes the executable that is running it and
// the embedded unit template.
func TestInstallRunDefaultsBinaryToRunningExecutable(t *testing.T) {
	assets := seedStagedAssets(t)
	dest := t.TempDir()

	var out, errb bytes.Buffer
	code := inboundinstall.Run([]string{
		"-destdir", dest,
		"-assets-dir", assets,
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("staged install exited %d, want 0 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("locate the running test executable: %v", err)
	}
	want, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("read the running test executable: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "usr", "local", "bin", "aiboxd"))
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("installed binary is not the running executable (%d bytes vs %d)", len(got), len(want))
	}
	unit, err := os.ReadFile(filepath.Join(dest, "usr", "local", "lib", "systemd", "system", "aiboxd.service"))
	if err != nil {
		t.Fatalf("read installed unit: %v", err)
	}
	if !strings.Contains(string(unit), "ExecStart=/usr/local/bin/aiboxd ") {
		t.Errorf("installed unit does not come from the embedded template:\n%s", unit)
	}
	if !strings.Contains(string(unit), "ExecReload=/bin/kill -HUP $MAINPID") {
		t.Errorf("installed unit has no ExecReload:\n%s", unit)
	}
}

// TestInstallUsageDocumentsEveryAcceptedFlag: both usage pages must document
// every flag their Run function accepts, including -config and -h/-help.
func TestInstallUsageDocumentsEveryAcceptedFlag(t *testing.T) {
	for _, tc := range []struct {
		name  string
		page  string
		flags []string
	}{
		{
			name: "install",
			page: inboundinstall.Usage(),
			flags: []string{
				"prefix", "destdir", "assets-prefix", "assets-dir", "unitdir",
				"configdir", "binary", "backend", "state-dir", "log-file", "config", "h", "help",
			},
		},
		{
			name: "uninstall",
			page: inboundinstall.UninstallUsage(),
			flags: []string{
				"prefix", "destdir", "assets-prefix", "unitdir", "configdir",
				"state-dir", "log-file", "config", "purge", "h", "help",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, flag := range tc.flags {
				if !installPageDocumentsFlag(tc.page, "-"+flag) {
					t.Errorf("%s usage does not document -%s:\n%s", tc.name, flag, tc.page)
				}
			}
		})
	}
}

// TestUninstallRunPurgeRemovesStagedConfigStateAndLog: `aiboxd uninstall
// -destdir DIR -purge` removes the staged config/state/log and never touches
// the live host paths.
func TestUninstallRunPurgeRemovesStagedConfigStateAndLog(t *testing.T) {
	dest := t.TempDir()
	staged := []string{
		"etc/aiboxd/config.toml",
		"var/lib/aiboxd/token",
		"var/log/aiboxd.log",
	}
	for _, rel := range staged {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}

	hostPaths := []string{"/etc/aiboxd/config.toml", "/var/lib/aiboxd", "/var/log/aiboxd.log"}
	before := make([]bool, len(hostPaths))
	for i, p := range hostPaths {
		_, err := os.Lstat(p)
		before[i] = err == nil
	}

	var out, errb bytes.Buffer
	code := inboundinstall.UninstallRun([]string{"-destdir", dest, "-purge"}, &out, &errb)
	if code != 0 {
		t.Fatalf("uninstall -destdir ... -purge exited %d, want 0 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	for _, rel := range staged {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err == nil {
			t.Errorf("uninstall -purge left staged %s behind", rel)
		}
	}
	for i, p := range hostPaths {
		_, err := os.Lstat(p)
		if (err == nil) != before[i] {
			t.Errorf("uninstall -destdir ... -purge changed host path %s", p)
		}
	}
}

// TestUninstallRunPurgeRemovesConfiguredStateAndLog: the CLI flags -state-dir
// and -log-file route through to the purge, so custom state and log paths under
// the DESTDIR are removed while the default paths staged beside them survive.
func TestUninstallRunPurgeRemovesConfiguredStateAndLog(t *testing.T) {
	dest := t.TempDir()
	custom := []string{
		"srv/aiboxd-state/token",
		"srv/aiboxd-state/jail/rootfs.img",
		"var/log/aiboxd-custom.log",
	}
	for _, rel := range custom {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("custom"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}
	defaults := []string{
		"var/lib/aiboxd/token",
		"var/log/aiboxd.log",
	}
	for _, rel := range defaults {
		p := filepath.Join(dest, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte("default"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", rel, err)
		}
	}

	var out, errb bytes.Buffer
	code := inboundinstall.UninstallRun([]string{
		"-destdir", dest,
		"-purge",
		"-state-dir", "/srv/aiboxd-state",
		"-log-file", "/var/log/aiboxd-custom.log",
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("uninstall -destdir ... -purge -state-dir ... -log-file ... exited %d, want 0 (stdout %q stderr %q)",
			code, out.String(), errb.String())
	}
	for _, rel := range custom {
		if _, err := os.Lstat(filepath.Join(dest, rel)); err == nil {
			t.Errorf("uninstall -purge left configured %s behind", rel)
		}
	}
	for _, rel := range defaults {
		got, err := os.ReadFile(filepath.Join(dest, rel))
		if err != nil {
			t.Errorf("uninstall -purge removed default path %s: %v", rel, err)
			continue
		}
		if string(got) != "default" {
			t.Errorf("uninstall -purge changed default path %s: %q", rel, got)
		}
	}
}

// TestInstallRunRejectsInvalidStateAndLogPaths: the CLI refuses relative,
// ".." and root paths before writing anything under DESTDIR.
func TestInstallRunRejectsInvalidStateAndLogPaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		logFile  string
	}{
		{"relative state dir", "relative/state", ""},
		{"relative log file", "", "relative.log"},
		{"escaping state dir", "../../escape-sentinel", ""},
		{"root log file", "", "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedStagedAssets(t)
			dest := t.TempDir()
			args := []string{"-destdir", dest, "-assets-dir", assets}
			if tc.stateDir != "" {
				args = append(args, "-state-dir", tc.stateDir)
			}
			if tc.logFile != "" {
				args = append(args, "-log-file", tc.logFile)
			}
			var out, errb bytes.Buffer
			code := inboundinstall.Run(args, &out, &errb)
			if code == 0 {
				t.Fatalf("install exited 0 for invalid paths (stdout %q)", out.String())
			}
			entries, err := os.ReadDir(dest)
			if err != nil {
				t.Fatalf("read dest: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("install wrote into DESTDIR despite refusing: %v", entries)
			}
		})
	}
}

// TestUninstallRunRefusesPurgePathEscape: `uninstall -destdir DIR -purge` with
// a relative, ".." or root state/log path exits non-zero before removing
// anything, and a sentinel outside DESTDIR survives.
func TestUninstallRunRefusesPurgePathEscape(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateDir string
		logFile  string
	}{
		{"escaping state dir", "../../escape-sentinel", ""},
		{"escaping log file", "", "../../escape-sentinel"},
		{"relative log file", "", "relative.log"},
		{"root state dir", "/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stage := filepath.Join(root, "a", "stage")
			sentinel := filepath.Join(root, "escape-sentinel")
			staged := []string{
				filepath.Join(stage, "etc/aiboxd/config.toml"),
				filepath.Join(stage, "var/lib/aiboxd/token"),
			}
			for _, p := range append(staged, sentinel) {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatalf("mkdir for %s: %v", p, err)
				}
				if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
					t.Fatalf("seed %s: %v", p, err)
				}
			}
			args := []string{"-destdir", stage, "-purge"}
			if tc.stateDir != "" {
				args = append(args, "-state-dir", tc.stateDir)
			}
			if tc.logFile != "" {
				args = append(args, "-log-file", tc.logFile)
			}
			var out, errb bytes.Buffer
			code := inboundinstall.UninstallRun(args, &out, &errb)
			if code == 0 {
				t.Fatalf("uninstall exited 0 for invalid paths (stdout %q stderr %q)", out.String(), errb.String())
			}
			for _, p := range append(staged, sentinel) {
				if _, err := os.Lstat(p); err != nil {
					t.Errorf("refusal removed %s: %v", p, err)
				}
			}
		})
	}
}

// TestInstallRunRefusesEscapingLayoutFlags: the CLI refuses -configdir and
// -prefix paths that escape DESTDIR before writing anything outside it.
func TestInstallRunRefusesEscapingLayoutFlags(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flag        string
		value       string
		sentinelRel string
	}{
		{"configdir", "-configdir", "../../config-sentinel", "config-sentinel/config.toml.example"},
		{"prefix", "-prefix", "../../prefix-sentinel", "prefix-sentinel/bin/aiboxd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedStagedAssets(t)
			root := t.TempDir()
			stage := filepath.Join(root, "a", "stage")
			if err := os.MkdirAll(stage, 0o755); err != nil {
				t.Fatalf("mkdir stage: %v", err)
			}
			sentinel := filepath.Join(root, tc.sentinelRel)
			if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
				t.Fatalf("mkdir sentinel dir: %v", err)
			}
			if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
				t.Fatalf("seed sentinel: %v", err)
			}
			var out, errb bytes.Buffer
			code := inboundinstall.Run([]string{
				"-destdir", stage, "-assets-dir", assets, tc.flag, tc.value,
			}, &out, &errb)
			if code == 0 {
				t.Fatalf("install exited 0 for escaping %s\n%s", tc.flag, out.String())
			}
			if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
				t.Errorf("install changed outside sentinel %s: %q, %v", sentinel, got, err)
			}
			entries, err := os.ReadDir(stage)
			if err != nil {
				t.Fatalf("read stage: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("install wrote into DESTDIR despite refusing: %v", entries)
			}
		})
	}
}

// TestUninstallRunRefusesEscapingLayoutFlags: the CLI refuses -configdir and
// -prefix paths that escape DESTDIR before removing anything outside it.
func TestUninstallRunRefusesEscapingLayoutFlags(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flag        string
		value       string
		sentinelRel string
	}{
		{"configdir", "-configdir", "../../config-sentinel", "config-sentinel/config.toml.example"},
		{"prefix", "-prefix", "../../prefix-sentinel", "prefix-sentinel/bin/aiboxd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			stage := filepath.Join(root, "a", "stage")
			sentinel := filepath.Join(root, tc.sentinelRel)
			for _, p := range []string{sentinel, filepath.Join(stage, "etc/aiboxd/config.toml.example")} {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
				}
				if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
					t.Fatalf("seed %s: %v", p, err)
				}
			}
			var out, errb bytes.Buffer
			code := inboundinstall.UninstallRun([]string{
				"-destdir", stage, tc.flag, tc.value,
			}, &out, &errb)
			if code == 0 {
				t.Fatalf("uninstall exited 0 for escaping %s\n%s", tc.flag, out.String())
			}
			if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
				t.Errorf("uninstall changed outside sentinel %s: %q, %v", sentinel, got, err)
			}
			if got, err := os.ReadFile(filepath.Join(stage, "etc/aiboxd/config.toml.example")); err != nil || string(got) != "keep" {
				t.Errorf("refusal removed staged file: %q, %v", got, err)
			}
		})
	}
}

// TestInstallRunRefusesUnsafeAssetsPrefix: newline and quote in -assets-prefix
// are refused before writing anything.
func TestInstallRunRefusesUnsafeAssetsPrefix(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"newline", "/usr/share/aiboxd/assets\n[evil]"},
		{"quote", `/usr/share/aiboxd/assets"x`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assets := seedStagedAssets(t)
			dest := t.TempDir()
			var out, errb bytes.Buffer
			code := inboundinstall.Run([]string{
				"-destdir", dest, "-assets-dir", assets, "-assets-prefix", tc.value,
			}, &out, &errb)
			if code == 0 {
				t.Fatalf("install exited 0 for unsafe assets-prefix (stdout %q)", out.String())
			}
			entries, err := os.ReadDir(dest)
			if err != nil {
				t.Fatalf("read dest: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("install wrote into DESTDIR despite refusing: %v", entries)
			}
		})
	}
}

// TestUninstallRunRefusesSymlinkedDestDirComponent: CLI plain uninstall with
// -configdir /etc/aiboxd refuses a symlinked etc component under DESTDIR.
func TestUninstallRunRefusesSymlinkedDestDirComponent(t *testing.T) {
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	outside := filepath.Join(root, "outside-sentinel")
	sentinel := filepath.Join(outside, "aiboxd", "config.toml.example")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatalf("mkdir sentinel dir: %v", err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed sentinel: %v", err)
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatalf("mkdir stage: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(stage, "etc")); err != nil {
		t.Fatalf("symlink stage/etc: %v", err)
	}
	var out, errb bytes.Buffer
	code := inboundinstall.UninstallRun([]string{
		"-destdir", stage, "-configdir", "/etc/aiboxd",
	}, &out, &errb)
	if code == 0 {
		t.Fatalf("uninstall exited 0 for symlinked DESTDIR component\n%s", out.String())
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
		t.Errorf("uninstall changed outside sentinel %s: %q, %v", sentinel, got, err)
	}
}

// TestInstallRunRefusesSymlinkedDestDirComponent: CLI install refuses a
// symlinked component under DESTDIR and writes nothing outside it.
func TestInstallRunRefusesSymlinkedDestDirComponent(t *testing.T) {
	assets := seedStagedAssets(t)
	root := t.TempDir()
	stage := filepath.Join(root, "stage")
	outside := filepath.Join(root, "outside-sentinel")
	sentinel := filepath.Join(outside, "aiboxd", "config.toml.example")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatalf("mkdir sentinel dir: %v", err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed sentinel: %v", err)
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		t.Fatalf("mkdir stage: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(stage, "etc")); err != nil {
		t.Fatalf("symlink stage/etc: %v", err)
	}
	var out, errb bytes.Buffer
	code := inboundinstall.Run([]string{
		"-destdir", stage, "-assets-dir", assets, "-configdir", "/etc/aiboxd",
	}, &out, &errb)
	if code == 0 {
		t.Fatalf("install exited 0 for symlinked DESTDIR component\n%s", out.String())
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
		t.Errorf("install changed outside sentinel %s: %q, %v", sentinel, got, err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "aiboxd", "config.toml")); !os.IsNotExist(err) {
		t.Errorf("install wrote outside DESTDIR at %s: %v", filepath.Join(outside, "aiboxd", "config.toml"), err)
	}
	if _, err := os.Lstat(filepath.Join(stage, "usr")); !os.IsNotExist(err) {
		t.Errorf("install wrote into DESTDIR despite refusing: %v", err)
	}
}

// TestInstallRunWritesBackendFlagIntoConfig: -backend reaches the generated
// config.toml, and an unknown value is refused before writing anything.
func TestInstallRunWritesBackendFlagIntoConfig(t *testing.T) {
	assets := seedStagedAssets(t)
	dest := t.TempDir()
	var out, errb bytes.Buffer
	if code := inboundinstall.Run([]string{
		"-destdir", dest, "-assets-dir", assets, "-backend", "real",
	}, &out, &errb); code != 0 {
		t.Fatalf("install -backend real exited %d\n%s%s", code, out.String(), errb.String())
	}
	cfg, err := os.ReadFile(filepath.Join(dest, "etc/aiboxd/config.toml"))
	if err != nil {
		t.Fatalf("read generated config: %v", err)
	}
	if !strings.Contains(string(cfg), "\nbackend = \"real\"\n") {
		t.Errorf("config.toml does not carry the -backend value:\n%s", cfg)
	}

	badDest := t.TempDir()
	out.Reset()
	errb.Reset()
	if code := inboundinstall.Run([]string{
		"-destdir", badDest, "-assets-dir", assets, "-backend", "nope",
	}, &out, &errb); code == 0 {
		t.Fatalf("install accepted -backend nope\n%s", out.String())
	}
	if !strings.Contains(errb.String(), "backend") || !strings.Contains(errb.String(), "nope") {
		t.Errorf("failure does not name the invalid backend:\n%s", errb.String())
	}
	entries, err := os.ReadDir(badDest)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("install wrote into DESTDIR despite refusing -backend nope: %v", entries)
	}
}

// TestInstallRunRewritesExistingConfigBackendOnlyWhenFlagIsPassed: -backend
// reaches an existing config.toml only when the operator passed it; an
// unflagged reinstall leaves the operator's backend alone.
func TestInstallRunRewritesExistingConfigBackendOnlyWhenFlagIsPassed(t *testing.T) {
	// This drives the real command surface, which has no LookPath seam, so an
	// empty PATH is what makes detection deterministic: exec.LookPath then finds
	// neither frontend, install warns and writes "auto", and the bytes below are
	// the same on every machine. Without this the expected body would depend on
	// whichever firewall the developer happens to have installed.
	t.Setenv("PATH", t.TempDir())

	assets := seedStagedAssets(t)
	dest := t.TempDir()
	cfg := filepath.Join(dest, "etc/aiboxd/config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	const existing = "# operator comment\nbackend = \"fake\"\nhttp = \"127.0.0.1:9999\"\n"
	if err := os.WriteFile(cfg, []byte(existing), 0o644); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	var out, errb bytes.Buffer
	if code := inboundinstall.Run([]string{
		"-destdir", dest, "-assets-dir", assets, "-backend", "real",
	}, &out, &errb); code != 0 {
		t.Fatalf("install -backend real exited %d\n%s%s", code, out.String(), errb.String())
	}
	// The operator's three lines survive in order; the one addition is the
	// firewall-backend this host has no frontend for, inserted at the top.
	const want = "firewall-backend = \"auto\"\n# operator comment\nbackend = \"real\"\nhttp = \"127.0.0.1:9999\"\n"
	if got := string(mustReadFile(t, cfg)); got != want {
		t.Errorf("existing config.toml = %q, want %q", got, want)
	}

	out.Reset()
	errb.Reset()
	if code := inboundinstall.Run([]string{
		"-destdir", dest, "-assets-dir", assets,
	}, &out, &errb); code != 0 {
		t.Fatalf("install without -backend exited %d\n%s%s", code, out.String(), errb.String())
	}
	// The second run changes nothing: -backend was not passed, and the key is
	// already present so it is not inserted again.
	if got := string(mustReadFile(t, cfg)); got != want {
		t.Errorf("unflagged install changed existing config.toml: %q, want %q", got, want)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func installPageDocumentsFlag(page, flag string) bool {
	for _, line := range strings.Split(page, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == flag || strings.HasPrefix(trimmed, flag+" ") || strings.HasPrefix(trimmed, flag+"=") {
			return true
		}
	}
	return false
}
