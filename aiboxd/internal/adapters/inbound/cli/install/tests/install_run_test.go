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

// TestInstallRunDefaultsBinaryToSourceDirAiboxd: with no -binary, the staged
// installer must take <SourceDir>/aiboxd (the built binary `make install`
// produces), not <SourceDir>/aiboxd/aiboxd.
func TestInstallRunDefaultsBinaryToSourceDirAiboxd(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "contrib"), 0o755); err != nil {
		t.Fatalf("mkdir contrib: %v", err)
	}
	unit := "[Service]\nExecStart=<BINARY> -config <CONFIG_PATH> run -assets-dir <ASSETS_DIR>\n"
	if err := os.WriteFile(filepath.Join(src, "contrib", "aiboxd.service"), []byte(unit), 0o644); err != nil {
		t.Fatalf("write unit: %v", err)
	}
	const binBody = "#!/bin/sh\necho staged\n"
	if err := os.WriteFile(filepath.Join(src, "aiboxd"), []byte(binBody), 0o755); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	assets := seedStagedAssets(t)
	dest := t.TempDir()

	var out, errb bytes.Buffer
	code := inboundinstall.Run([]string{
		"-source", src,
		"-destdir", dest,
		"-assets-dir", assets,
	}, &out, &errb)
	if code != 0 {
		t.Fatalf("staged install exited %d, want 0 (stdout %q stderr %q)", code, out.String(), errb.String())
	}
	got, err := os.ReadFile(filepath.Join(dest, "usr", "local", "bin", "aiboxd"))
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if string(got) != binBody {
		t.Errorf("installed binary = %q, want %q", got, binBody)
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
				"configdir", "source", "binary", "config", "h", "help",
			},
		},
		{
			name: "uninstall",
			page: inboundinstall.UninstallUsage(),
			flags: []string{
				"prefix", "destdir", "assets-prefix", "unitdir", "configdir",
				"config", "h", "help",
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

func installPageDocumentsFlag(page, flag string) bool {
	for _, line := range strings.Split(page, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == flag || strings.HasPrefix(trimmed, flag+" ") || strings.HasPrefix(trimmed, flag+"=") {
			return true
		}
	}
	return false
}
