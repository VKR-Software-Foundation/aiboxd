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
				"configdir", "binary", "config", "h", "help",
			},
		},
		{
			name: "uninstall",
			page: inboundinstall.UninstallUsage(),
			flags: []string{
				"prefix", "destdir", "assets-prefix", "unitdir", "configdir",
				"config", "purge", "h", "help",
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

func installPageDocumentsFlag(page, flag string) bool {
	for _, line := range strings.Split(page, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == flag || strings.HasPrefix(trimmed, flag+" ") || strings.HasPrefix(trimmed, flag+"=") {
			return true
		}
	}
	return false
}
