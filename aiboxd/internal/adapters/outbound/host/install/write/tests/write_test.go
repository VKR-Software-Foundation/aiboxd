package tests

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
	"aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/write"
)

func TestSymlinkCreatesAndReplaces(t *testing.T) {
	opts := &options.Opts{DestDir: t.TempDir()}
	link := "/usr/share/aiboxd/assets/kata/root/vmlinux.container"
	if err := write.Symlink(opts, link, "vmlinux-6.1"); err != nil {
		t.Fatalf("Symlink create: %v", err)
	}
	full := opts.Under(link)
	fi, err := os.Lstat(full)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("installed path mode = %v, want symlink", fi.Mode())
	}
	target, err := os.Readlink(full)
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if target != "vmlinux-6.1" {
		t.Errorf("link target = %q, want vmlinux-6.1", target)
	}

	if err := write.Symlink(opts, link, "vmlinux-6.2"); err != nil {
		t.Fatalf("Symlink replace: %v", err)
	}
	target, err = os.Readlink(full)
	if err != nil {
		t.Fatalf("readlink after replace: %v", err)
	}
	if target != "vmlinux-6.2" {
		t.Errorf("link target after replace = %q, want vmlinux-6.2", target)
	}
}

func TestContentWritesBodyAndMode(t *testing.T) {
	opts := &options.Opts{DestDir: t.TempDir()}
	dst := "/etc/aiboxd/config.toml"
	if code := write.Content(opts, dst, "hello\n", 0o600, io.Discard); code != options.ExitOK {
		t.Fatalf("Content code = %d, want %d", code, options.ExitOK)
	}
	body, err := os.ReadFile(opts.Under(dst))
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	if string(body) != "hello\n" {
		t.Errorf("written body = %q, want hello\\n", body)
	}
	fi, err := os.Stat(opts.Under(dst))
	if err != nil {
		t.Fatalf("stat written file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("written mode = %04o, want 0600", fi.Mode().Perm())
	}
}

func TestFileCopiesSource(t *testing.T) {
	src := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(src, []byte("binary"), 0o644); err != nil {
		t.Fatalf("seed source: %v", err)
	}
	opts := &options.Opts{DestDir: t.TempDir()}
	dst := "/usr/local/bin/aiboxd"
	if code := write.File(opts, src, dst, 0o755, io.Discard); code != options.ExitOK {
		t.Fatalf("File code = %d, want %d", code, options.ExitOK)
	}
	body, err := os.ReadFile(opts.Under(dst))
	if err != nil {
		t.Fatalf("read copied file: %v", err)
	}
	if string(body) != "binary" {
		t.Errorf("copied body = %q, want binary", body)
	}
	fi, err := os.Stat(opts.Under(dst))
	if err != nil {
		t.Fatalf("stat copied file: %v", err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("copied mode = %04o, want 0755", fi.Mode().Perm())
	}
}

// TestFileCopyFailureDoesNotClearProgressLine pins L7: a failed copy must not
// clear the in-place progress line before the error message prints.
func TestFileCopyFailureDoesNotClearProgressLine(t *testing.T) {
	src := filepath.Join(t.TempDir(), "aiboxd")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatalf("seed source: %v", err)
	}
	var prog bytes.Buffer
	opts := &options.Opts{
		DestDir: t.TempDir(),
		FS: &options.FSOps{
			CopyProgress: func(dst, src *os.File, progress *fetch.Progress) (int64, error) {
				progress.Add(3)
				return 3, errors.New("disk full")
			},
		},
		Progress: fetch.ProgressConfig{
			Writer: &prog,
			Mode:   fetch.ProgressTTY,
			Now:    func() time.Time { return time.Unix(1000, 0) },
		},
	}
	var errb bytes.Buffer
	code := write.File(opts, src, "/usr/local/bin/aiboxd", 0o755, &errb)
	if code != options.ExitFail {
		t.Fatalf("File code = %d, want %d", code, options.ExitFail)
	}
	got := prog.String()
	if got == "" || !strings.Contains(got, "%") {
		t.Fatalf("progress did not draw before the copy failed: %q", got)
	}
	if strings.HasSuffix(got, "\r") {
		t.Errorf("failed copy cleared the progress line before the error message: %q", got)
	}
	if !strings.Contains(errb.String(), "disk full") {
		t.Errorf("error message missing from stderr: %q", errb.String())
	}
}

func TestCreateRuntimeDirs(t *testing.T) {
	opts := options.DefaultOpts()
	opts.DestDir = t.TempDir()
	if err := write.CreateRuntimeDirs(opts); err != nil {
		t.Fatalf("CreateRuntimeDirs: %v", err)
	}
	for _, dir := range options.RuntimeDirs(opts) {
		fi, err := os.Stat(opts.Under(dir))
		if err != nil {
			t.Errorf("stat %s: %v", dir, err)
			continue
		}
		if !fi.IsDir() {
			t.Errorf("%s is not a directory", dir)
		}
	}
}
