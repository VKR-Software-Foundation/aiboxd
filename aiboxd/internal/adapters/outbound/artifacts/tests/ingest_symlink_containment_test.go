package tests

import (
	"archive/tar"
	"context"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts"
)

// newSymlinkStore builds a store over one layer with mkfs stubbed out, so the
// symlink-containment assertions observe the staging tree and host paths rather
// than requiring mkfs.ext4.
func newSymlinkStore(t *testing.T, entries []tarEntry, resolvers []string) *artifacts.Store {
	t.Helper()
	src := newFixtureSource(t, [][]tarEntry{entries}, representableUser(t, fixtureImageConfig()))
	return newTestStoreWithConfig(t, artifacts.Config{
		Source:    src,
		Resolvers: resolvers,
		Run: func(_ context.Context, _ string, _ ...string) error {
			return nil
		},
	})
}

// TestIngestRefusesSymlinkedEtcParent: an image layer may ship /etc as a
// symlink to a host path. WriteResolvConf must refuse the symlinked parent
// rather than create, chmod and chown resolv.conf in the host directory.
func TestIngestRefusesSymlinkedEtcParent(t *testing.T) {
	requireApplyCapable(t)
	outside := t.TempDir()
	entries := []tarEntry{
		{name: "etc", mode: 0o777, typeflag: tar.TypeSymlink, linkname: outside},
	}
	store := newSymlinkStore(t, entries, []string{"203.0.113.9"})
	ref := mustRef(t, "fixture.test/symlink-etc:1")

	if _, err := store.Materialize(context.Background(), ref); err == nil {
		t.Fatal("Materialize with etc -> host directory = nil error, want a refusal")
	}
	if _, err := os.Lstat(filepath.Join(outside, "resolv.conf")); !os.IsNotExist(err) {
		t.Fatalf("resolv.conf was created outside the staging root at %s (lstat err=%v): "+
			"the write followed the etc symlink", filepath.Join(outside, "resolv.conf"), err)
	}
	assertNoCachedArtifact(t, store, ref)
}

// TestIngestRefusesSymlinkedWorkspaceParent: /vercel as a symlink to a host
// directory must not let EnsureWorkingDir create and chown <outside>/sandbox.
func TestIngestRefusesSymlinkedWorkspaceParent(t *testing.T) {
	requireApplyCapable(t)
	outside := t.TempDir()
	entries := []tarEntry{
		{name: "vercel", mode: 0o777, typeflag: tar.TypeSymlink, linkname: outside},
	}
	store := newSymlinkStore(t, entries, nil)
	ref := mustRef(t, "fixture.test/symlink-workspace:1")

	if _, err := store.Materialize(context.Background(), ref); err == nil {
		t.Fatal("Materialize with vercel -> host directory = nil error, want a refusal")
	}
	if _, err := os.Lstat(filepath.Join(outside, "sandbox")); !os.IsNotExist(err) {
		t.Fatalf("%s was created outside the staging root (lstat err=%v): the working "+
			"directory write followed the vercel symlink", filepath.Join(outside, "sandbox"), err)
	}
	assertNoCachedArtifact(t, store, ref)
}

// TestIngestRefusesSymlinkedWorkspaceTarget: a symlink at the final workspace
// path (vercel/sandbox -> host directory) must be refused rather than chowned.
func TestIngestRefusesSymlinkedWorkspaceTarget(t *testing.T) {
	requireApplyCapable(t)
	outside := t.TempDir()
	target := filepath.Join(outside, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := []tarEntry{
		{name: "vercel/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "vercel/sandbox", mode: 0o777, typeflag: tar.TypeSymlink, linkname: target},
	}
	store := newSymlinkStore(t, entries, nil)
	ref := mustRef(t, "fixture.test/symlink-workspace-target:1")

	if _, err := store.Materialize(context.Background(), ref); err == nil {
		t.Fatal("Materialize with vercel/sandbox -> host directory = nil error, want a refusal")
	}
	if _, err := os.Lstat(target); err != nil {
		t.Fatalf("the symlink target %s disappeared: %v", target, err)
	}
	assertNoCachedArtifact(t, store, ref)
}

// TestApplyLayersDoesNotWriteThroughSymlinkParent proves the tar extraction
// step itself stays beneath the tree: a layer with etc -> host path followed by
// etc/passwd must not create the file in the host directory.
func TestApplyLayersDoesNotWriteThroughSymlinkParent(t *testing.T) {
	requireApplyCapable(t)
	outside := t.TempDir()
	entries := []tarEntry{
		{name: "etc", mode: 0o777, typeflag: tar.TypeSymlink, linkname: outside},
		{name: "etc/passwd", mode: 0o644, body: "root:x:0:0::/root:/bin/sh\n"},
	}
	store := newSymlinkStore(t, entries, nil)
	ref := mustRef(t, "fixture.test/symlink-apply:1")

	if _, err := store.Materialize(context.Background(), ref); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "passwd")); !os.IsNotExist(err) {
		t.Fatalf("%s was created outside the staging root (lstat err=%v): tar extraction "+
			"followed the etc symlink", filepath.Join(outside, "passwd"), err)
	}
}

// TestIngestStillAcceptsLegitimateSymlinks: a normal image symlink inside the
// tree (bin -> usr/bin) is image content and must still ingest, with the
// container's resolv.conf written as usual.
func TestIngestStillAcceptsLegitimateSymlinks(t *testing.T) {
	requireApplyCapable(t)
	entries := []tarEntry{
		{name: "usr/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "usr/bin/", mode: 0o755, typeflag: tar.TypeDir},
		{name: "usr/bin/tool", mode: 0o755, body: "#!/bin/sh\n"},
		{name: "bin", mode: 0o777, typeflag: tar.TypeSymlink, linkname: "usr/bin"},
		{name: "etc/", mode: 0o755, typeflag: tar.TypeDir},
	}
	store := newSymlinkStore(t, entries, []string{"203.0.113.9"})
	ref := mustRef(t, "fixture.test/legit-symlink:1")
	if _, err := store.Materialize(context.Background(), ref); err != nil {
		t.Fatalf("Materialize with a legitimate in-root symlink: %v", err)
	}

	tree := cachedTree(t, store, ref)
	info, err := os.Lstat(filepath.Join(tree, "bin"))
	if err != nil {
		t.Fatalf("lstat bin: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("bin mode = %v, want a symlink preserved from the image", info.Mode())
	}
	if got := readFile(t, filepath.Join(tree, "usr/bin/tool")); got != "#!/bin/sh\n" {
		t.Fatalf("usr/bin/tool = %q, want the image's file", got)
	}
	if got := readFile(t, filepath.Join(tree, resolvconfPathInTree)); got != "nameserver 203.0.113.9\n" {
		t.Fatalf("%s = %q, want the configured resolver", resolvconfPathInTree, got)
	}
}
