package tests

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aiboxd/aiboxd/demo/internal/layers"
	"github.com/containerd/containerd/v2/pkg/archive"
)

// requireApplyCapable skips when the process cannot chown to arbitrary
// uids, which archive.Apply needs for layer ownership.
func requireApplyCapable(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("archive.Apply needs root or a user namespace; run `unshare -r go test ./...`")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(p, 0, 0); err != nil {
		t.Skipf("cannot chown in this environment (%v); run `unshare -r go test ./...`", err)
	}
}

func applyNamed(t *testing.T, dir, name string) {
	t.Helper()
	b, err := layers.SynthBytes(name)
	if err != nil {
		t.Fatalf("SynthBytes(%s): %v", name, err)
	}
	if _, err := archive.Apply(context.Background(), dir, bytes.NewReader(b)); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

func TestWhiteoutResolution(t *testing.T) {
	requireApplyCapable(t)
	dir := t.TempDir()
	applyNamed(t, dir, "01-base.tar")
	applyNamed(t, dir, "02-whiteout.tar")
	applyNamed(t, dir, "03-opaque.tar")

	exists := func(rel string) bool {
		_, err := os.Lstat(filepath.Join(dir, rel))
		return err == nil
	}

	if exists("a/gone") {
		t.Error("/a/gone still present after .wh.gone whiteout")
	}
	if !exists("a/stays") {
		t.Error("/a/stays was removed; whiteout must only delete its own target")
	}
	if exists("b/stays") {
		t.Error("/b/stays still present after opaque whiteout on /b")
	}
	if !exists("b/new") {
		t.Error("/b/new missing; the upper layer's own entry must survive the opaque whiteout")
	}
	if exists("a/.wh.gone") {
		t.Error("the whiteout file itself is visible on disk; it must be consumed")
	}
	if exists("b/" + layers.OpaqueWhiteout) {
		t.Error("the opaque whiteout marker is visible on disk; it must be consumed")
	}
	if !exists("etc/hostname") {
		t.Error("/etc/hostname vanished unexpectedly")
	}
	b, err := os.ReadFile(filepath.Join(dir, "etc/hostname"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "demo" {
		t.Errorf("etc/hostname = %q, want %q", b, "demo")
	}
}

func TestMetaLayerAppliesAttributes(t *testing.T) {
	requireApplyCapable(t)
	dir := t.TempDir()
	applyNamed(t, dir, "04-meta.tar")

	st, err := os.Lstat(filepath.Join(dir, "meta/setuid"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 || st.Mode()&os.ModeSetuid == 0 {
		t.Errorf("meta/setuid mode = %v, want setuid 0755", st.Mode())
	}

	st, err = os.Lstat(filepath.Join(dir, "meta/sticky"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSticky == 0 {
		t.Errorf("meta/sticky mode = %v, want sticky bit set", st.Mode())
	}

	h1, err := os.Lstat(filepath.Join(dir, "meta/h1"))
	if err != nil {
		t.Fatal(err)
	}
	h2, err := os.Lstat(filepath.Join(dir, "meta/h2"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(h1, h2) {
		t.Error("meta/h1 and meta/h2 are not hardlinks to the same inode")
	}

	fi, err := os.Lstat(filepath.Join(dir, "meta/fifo"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeNamedPipe == 0 {
		t.Errorf("meta/fifo mode = %v, want a FIFO", fi.Mode())
	}

	tgt, err := os.Readlink(filepath.Join(dir, "meta/abs"))
	if err != nil {
		t.Fatal(err)
	}
	if tgt != "/etc/hostname" {
		t.Errorf("meta/abs -> %q, want /etc/hostname", tgt)
	}
	tgt, err = os.Readlink(filepath.Join(dir, "meta/rel"))
	if err != nil {
		t.Fatal(err)
	}
	if tgt != "../etc/hostname" {
		t.Errorf("meta/rel -> %q, want ../etc/hostname", tgt)
	}
}
