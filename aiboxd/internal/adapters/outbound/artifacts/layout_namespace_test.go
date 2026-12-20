package artifacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The materialisation tests drive the store through package-private helpers
// (newTestStore, newFixtureSource, layerBlob, applyLayers) and assert the exact
// on-disk layout, including the mknod/chown paths that cannot be reached from
// an exported API.
// They are grouped by behaviour, not by source file.

// ==== from artifacts_test.go ====
// ---------------------------------------------------------------------------
// Fixtures
//
// Layers are built in-process with archive/tar, so no test needs a registry or
// the network. The demo drives the same pipeline from a directory of tars
// (demo/cmd/ingest/main.go:103-104, applyFromDir :169-222); these fixtures are
// that shape: an ordered list of layer tars applied in sequence.
// ---------------------------------------------------------------------------

// Images and sandboxes live in two disjoint subtrees, so no client-chosen sandbox id can reach or destroy a cached image.

// imageTreeRoot is <Root>/images: the ONLY place a cached image lives.
func imageTreeRoot(store *Store) string { return filepath.Join(store.root, "images") }

// sandboxTreeRoot is <Root>/sandboxes: the ONLY place a per-sandbox clone lives.
func sandboxTreeRoot(store *Store) string { return filepath.Join(store.root, "sandboxes") }

// escapes reports whether a filepath.Rel result leaves its parent: it is ".." or
// starts with "../". Testing for a ".." PREFIX instead would reject a legal
// filename that merely begins with dots, such as "...x".
func escapes(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// assertInside fails unless child is strictly inside parent.
func assertInside(t *testing.T, child, parent, what string) {
	t.Helper()
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("%s = %q is not inside %q (rel=%q, err=%v)", what, child, parent, rel, err)
	}
}

// TestSandboxNameCannotCollideWithTheImageCache is finding 1.
//
// The property under test is STRUCTURAL, not a spelling: no sandbox id, of any
// shape the id charset permits, can make Writable land inside the image tree or
// make Discard remove anything under it. The subtree is chosen by which
// operation is running (Writable writes sandboxes/, Materialize writes images/),
// never derived from the value, so no id is special — including the ids below
// that WOULD have collided under the old single-root layout.
//
// That is why the test is a table over ids rather than one name, and why it never
// boots: the failure it guards against is a filesystem-layout collision, and a
// boot would only re-assert what the jailer allows.
//
// THE MUTATION IT CATCHES: put the clone back at <Root>/<sandboxID> and Discard
// back to RemoveAll(<Root>/<id>) (the old single-root layout). Then a cached ref
// whose key equals a sandbox id lands in the same directory, and Discarding that
// sandbox deletes the cached image. Restore that layout and this test goes red
// on every row whose id equals a cache key.
//
// ON THE IDS: the sandbox id is chosen by the CLIENT — handlers_sandbox.go:101-106
// passes the request's name straight through as the id, so this is an
// unauthenticated local request with no malicious image involved. The ids here
// use only [a-z0-9.-] on purpose: '_' is legal in domain's id alphabet
// (domain/sandbox.go:193-207) but the jailer REFUSES it in an instance id
// ("Invalid char (_)"), so a '_' id never reaches the runtime and would make this
// test vacuous in exactly the way the operator observed. '.' and '-' are legal
// for both, and they are enough to collide with a sanitised ref: "alpine:3.20"
// becomes "alpine-3.20" once ':' maps to '-'.
func TestSandboxNameCannotCollideWithTheImageCache(t *testing.T) {
	root := reflinkTempDir(t)
	store := newStoreForLayoutTest(t, root)

	ref := mustRef(t, "alpine:3.20")

	// The cached image is SEEDED, not built: whether archive.Apply can lchown (it
	// needs a user namespace) is a different test's problem, and this one must run
	// in the plain `go test ./...` that gates the repo. The only thing the
	// collision needs is a populated cache directory at the location Materialize
	// would have used, with byte-identifiable content.
	imageDir := store.artifactDir(ref)
	refRootFS := filepath.Join(imageDir, "rootfs.ext4")
	if err := os.MkdirAll(filepath.Join(imageDir, "rootfs", "vercel", "sandbox"), 0o755); err != nil {
		t.Fatalf("seed cache dir: %v", err)
	}
	if err := os.WriteFile(refRootFS, []byte("cached image bytes"), 0o644); err != nil {
		t.Fatalf("seed cached image: %v", err)
	}
	art := sandbox.Artifact{Ref: ref, ImagePath: refRootFS}

	// The assertions below use the IMAGE'S OWN DIRECTORY rather than the images/
	// constant, so the test still says something under a mutation that moves the
	// cache: this is the directory the collision destroyed, whichever tree it is
	// in.
	imageBefore := treeSnapshot(t, imageDir)
	if len(imageBefore) == 0 {
		t.Fatalf("the cache directory %q is empty after seeding; the test would prove nothing", imageDir)
	}

	// refKeySpelling is the cached ref's key with ':' and '@' mapped to '-', i.e.
	// a spelling that collided with the cache under the old layout and that the
	// jailer accepts. It is computed from the ref so the row tracks the fixture.
	refKeySpelling := strings.NewReplacer(":", "-", "@", "-", "/", ".").Replace(ref.String())
	if refKeySpelling == ref.String() {
		t.Fatalf("fixture ref %q has no character the mapping would rewrite; pick another", ref)
	}

	ids := []struct {
		name string
		id   string
		why  string
	}{
		{
			name: "would have been the cache key",
			id:   refKeySpelling,
			why:  "the closest legal-to-the-jailer spelling of a cached ref's key",
		},
		{
			name: "the readable slug",
			id:   sanitiseSlug(ref),
			why:  "the exact key the cache uses today, in case the key scheme changes back",
		},
		{
			name: "dots only",
			id:   strings.Repeat(".", 3) + "x",
			why:  "a name that looks like a relative path component",
		},
		{
			name: "innocent",
			id:   "sb-innocent",
			why:  "the control: an ordinary id must behave like every other",
		},
		{
			name: "long",
			id:   "sandbox-" + strings.Repeat("a", 60) + ".1",
			why:  "a long id must not be truncated into the image tree",
		},
	}

	for _, tc := range ids {
		t.Run(tc.name, func(t *testing.T) {
			// A sibling sandbox whose clone must survive every other Discard.
			innocent, err := store.Writable(context.Background(), art, "sb-bystander")
			if err != nil {
				t.Fatalf("Writable(sb-bystander): %v", err)
			}
			if rel, relErr := filepath.Rel(sandboxTreeRoot(store), innocent.WritablePath); relErr != nil ||
				rel == "." || escapes(rel) {
				t.Errorf("bystander WritablePath %q is not under %q", innocent.WritablePath, sandboxTreeRoot(store))
			}

			got, err := store.Writable(context.Background(), art, tc.id)
			if err != nil {
				t.Fatalf("Writable(%q): %v", tc.id, err)
			}

			// 1. The clone is under sandboxes/, in its own directory, nowhere
			// near the cache. Reported non-fatally so the destructive assertions
			// below still run under a mutation.
			if rel, relErr := filepath.Rel(sandboxTreeRoot(store), got.WritablePath); relErr != nil ||
				rel == "." || escapes(rel) {
				t.Errorf("WritablePath for %q = %q is not under %q; a sandbox id must not be able "+
					"to place a clone in the image tree (%s)", tc.id, got.WritablePath, sandboxTreeRoot(store), tc.why)
			}
			if rel, relErr := filepath.Rel(filepath.Join(sandboxTreeRoot(store), tc.id), got.WritablePath); relErr != nil ||
				rel == "." || escapes(rel) {
				t.Errorf("WritablePath for %q = %q is not inside its own subtree %q",
					tc.id, got.WritablePath, filepath.Join(sandboxTreeRoot(store), tc.id))
			}

			// 2. Creating it added nothing to the cache directory.
			if after := treeSnapshot(t, imageDir); !equalStringSlices(after, imageBefore) {
				t.Fatalf("Writable(%q) changed the cache directory %q: was %v, now %v; a sandbox id "+
					"must not reach the image tree (%s)", tc.id, imageDir, imageBefore, after, tc.why)
			}

			// 3. Discard — the Stop path — removes this sandbox's subtree and
			// nothing else.
			if err := store.Discard(context.Background(), tc.id); err != nil {
				t.Fatalf("Discard(%q): %v", tc.id, err)
			}
			if _, err := os.Stat(got.WritablePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Discard(%q) left its own clone %q behind (err=%v)", tc.id, got.WritablePath, err)
			}
			if _, err := os.Stat(innocent.WritablePath); err != nil {
				t.Fatalf("Discard(%q) removed an unrelated sandbox's clone %q: %v; Discard "+
					"must remove one sandbox's own subtree", tc.id, innocent.WritablePath, err)
			}

			// 4. The cached image is untouched, by name and by weight.
			if _, err := os.Stat(art.ImagePath); err != nil {
				t.Fatalf("the cached image %q is GONE after Discarding a sandbox named %q: %v; "+
					"one unauthenticated Stop destroyed an image every other sandbox depends on",
					art.ImagePath, tc.id, err)
			}
			if info, err := os.Stat(art.ImagePath); err != nil || info.Size() == 0 {
				t.Fatalf("cached image %q is empty or unreadable after Discard(%q): %v",
					art.ImagePath, tc.id, err)
			}
			if after := treeSnapshot(t, imageDir); !equalStringSlices(after, imageBefore) {
				t.Fatalf("Discard(%q) changed the cache directory %q: was %v, now %v; a sandbox "+
					"name must not be able to delete a cached image", tc.id, imageDir, imageBefore, after)
			}
		})
	}
}

// equalStringSlices compares two snapshots element-wise; both are sorted by
// filepath.Walk's lexical order.
func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestTwoRefsThatSanitiseAlikeGetSeparateTrees is finding 2, first half: the
// cache key must be INJECTIVE over the ref string.
//
// "a/b:1" and "a_b:1" are two different refs that the old '_' mapping folded to
// ONE directory, so one rootfs/ served both images and both refs' cached
// artifacts were the same files. A readable slug plus a short hash of the full
// ref keeps the directory debuggable while making the two distinct.
func TestTwoRefsThatSanitiseAlikeGetSeparateTrees(t *testing.T) {
	root := reflinkTempDir(t)
	store := newStoreForLayoutTest(t, root)

	first := mustRef(t, "a/b:1")
	second := mustRef(t, "a_b:1")
	if first.String() == second.String() {
		t.Fatalf("fixture refs are identical (%q); the test would prove nothing", first)
	}
	if sanitiseSlug(first) == sanitiseSlug(second) {
		t.Logf("the readable slugs collide (%q), which is expected and harmless: the hash "+
			"suffix is what makes the key injective", sanitiseSlug(first))
	}

	dirA := store.artifactDir(first)
	dirB := store.artifactDir(second)
	if filepath.Base(dirA) == filepath.Base(dirB) {
		t.Fatalf("refs %q and %q share the cache key %q: the key is not injective, so one "+
			"rootfs serves both images and a sandbox can boot another image's filesystem",
			first, second, filepath.Base(dirA))
	}
	if dirA == dirB {
		t.Fatalf("both refs map to the artifact directory %q", dirA)
	}
	assertInside(t, dirA, imageTreeRoot(store), "artifact dir of "+first.String())
	assertInside(t, dirB, imageTreeRoot(store), "artifact dir of "+second.String())

	// The SAME ref must always produce the SAME key: the cache lookup and the
	// on-disk directory both depend on it, so a per-call random component would
	// re-flatten the image for every caller.
	if again := store.artifactDir(first); again != dirA {
		t.Fatalf("artifactDir(%q) is not deterministic: %q then %q", first, dirA, again)
	}

	// And the trees really are distinct on disk, with distinct contents: a file
	// written into one must not be visible in the other.
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(filepath.Join(d, "rootfs"), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dirA, "rootfs", "only-in-a"), []byte("a"), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirB, "rootfs", "only-in-a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a file written into %s is visible in %s (err=%v): the two refs share one "+
			"rootfs, so a sandbox can boot another image's filesystem", dirA, dirB, err)
	}
}

// TestAFailedBuildLeavesNoTreeBehind is finding 2, second half: a build must not
// inherit state from an earlier one and must not leave a partial tree that the
// next build adopts.
//
// The mutation is "build straight into the final tree": the failing first build
// leaves its half-applied rootfs there, and the successful second build inherits
// the stale file.
func TestAFailedBuildLeavesNoTreeBehind(t *testing.T) {
	requireApplyCapable(t)
	root := reflinkTempDir(t)
	store := newStoreForLayoutTest(t, root)

	ref := mustRef(t, "fixture.test/partial:1")
	dir := store.artifactDir(ref)

	// First build: the second layer fails, so the build stops after the first
	// layer has been applied.
	failing := newFixtureSource(t, [][]tarEntry{
		{{name: "stale.txt", mode: 0o644, body: "from the failed build"}},
		{{name: "never.txt", mode: 0o644, body: "x"}},
	}, representableUser(t, fixtureImageConfig()))
	store.source = failing
	if err := store.failLayer(failing, 1); err != nil {
		t.Fatalf("install failure hook: %v", err)
	}
	if _, err := store.Materialize(context.Background(), ref); err == nil {
		t.Fatal("Materialize with a failing layer = nil error, want the layer failure")
	}

	// Nothing that could later be adopted may remain: no final tree and no
	// staging directory.
	leftovers := treeSnapshot(t, dir)
	if len(leftovers) != 0 {
		t.Fatalf("the failed build left %d entries under %q: %v; the next build would "+
			"adopt a partially-populated tree", len(leftovers), dir, leftovers)
	}

	// Second build of the SAME ref, now succeeding: it must not see the stale
	// file the failed build wrote. mkfs is stubbed in this store, so the
	// evidence is the staging tree the pack step is handed, not an ext4.
	store.source = newFixtureSource(t, [][]tarEntry{
		{{name: "fresh.txt", mode: 0o644, body: "from the good build"}},
	}, representableUser(t, fixtureImageConfig()))
	store.clearFailLayer()
	if _, err := store.Materialize(context.Background(), ref); err != nil {
		t.Fatalf("Materialize after a failed build: %v", err)
	}
	tree := filepath.Join(dir, "rootfs")
	if _, err := os.Stat(filepath.Join(tree, "fresh.txt")); err != nil {
		t.Fatalf("the successful build did not write fresh.txt into %q: %v", tree, err)
	}
	if _, err := os.Stat(filepath.Join(tree, "stale.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale.txt from the FAILED build is in the tree the second build packed "+
			"(%q, err=%v): a failed build must leave nothing for the next one to adopt", tree, err)
	}
}

// treeSnapshot lists every path under dir, relative to it, sorted. It is the
// evidence for "nothing was left behind": an absent dir and an empty dir are the
// same answer.
func treeSnapshot(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return relErr
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("walk %q: %v", dir, err)
	}
	return out
}

// TestDiscardAndReleaseStayInTheirOwnNamespace is the other half of finding 1:
// Discard (per sandbox) removes only the sandbox subtree, and Release (per ref)
// removes only the ref's — neither reaches the other's tree.
func TestDiscardAndReleaseStayInTheirOwnNamespace(t *testing.T) {
	root := reflinkTempDir(t)
	store := newStoreForLayoutTest(t, root)

	ref := mustRef(t, "registry.test/team/app:2")

	// The cached image is SEEDED rather than built, for the same reason as in
	// TestSandboxNameCannotCollideWithTheImageCache: building needs a user
	// namespace, and this test is about which subtree each operation touches.
	imageDir := store.artifactDir(ref)
	if err := os.MkdirAll(imageDir, 0o755); err != nil {
		t.Fatalf("seed cache dir: %v", err)
	}
	refRootFS := filepath.Join(imageDir, "rootfs.ext4")
	if err := os.WriteFile(refRootFS, []byte("cached image bytes"), 0o644); err != nil {
		t.Fatalf("seed cached image: %v", err)
	}
	art := sandbox.Artifact{Ref: ref, ImagePath: refRootFS}

	// The sandbox ids are chosen to COLLIDE with the cached ref under the old
	// layout, otherwise this test would pass with the defect present: "sb-keep"
	// can never reach a cache key, so it proves only that two ordinary names do
	// not interact. The colliding spelling is the ref with its separators mapped
	// to id-legal characters the jailer also accepts (no '_' — see the other
	// test's note on the jailer's instance-ID rule).
	colliding := strings.NewReplacer("/", ".", ":", "-", "@", "-").Replace(ref.String())
	if colliding == "sb-keep" {
		t.Fatalf("fixture produced a degenerate colliding id %q", colliding)
	}
	w, err := store.Writable(context.Background(), art, colliding)
	if err != nil {
		t.Fatalf("Writable(%q): %v", colliding, err)
	}

	// Release for a ref must not touch ANY sandbox clone — including one whose
	// name collides with the ref.
	if err := store.Release(context.Background(), ref); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if _, err := os.Stat(w.WritablePath); err != nil {
		t.Fatalf("Release(%q) removed the sandbox clone %q: %v", ref, w.WritablePath, err)
	}

	// Discard for an unknown sandbox must not touch the cached image, even when
	// its name is the cached ref's old key.
	if err := store.Discard(context.Background(), sanitiseSlug(ref)); err != nil {
		t.Fatalf("Discard(unknown): %v", err)
	}
	if _, err := os.Stat(art.ImagePath); err != nil {
		t.Fatalf("Discard of an unknown sandbox named %q removed the cached image %q: %v",
			sanitiseSlug(ref), art.ImagePath, err)
	}

	// And Discard of the real sandbox removes only its own subtree.
	if err := store.Discard(context.Background(), colliding); err != nil {
		t.Fatalf("Discard(%q): %v", colliding, err)
	}
	if _, err := os.Stat(w.WritablePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Discard left %q behind (err=%v)", w.WritablePath, err)
	}
	if _, err := os.Stat(art.ImagePath); err != nil {
		t.Fatalf("Discard removed the cached image %q: %v", art.ImagePath, err)
	}
}

// newStoreForLayoutTest builds a store over root with the real runner, so the
// mkfs/cp steps are observed rather than executed.
func newStoreForLayoutTest(t *testing.T, root string) *Store {
	t.Helper()
	store, err := New(Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig())),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// The layout tests are about WHERE things land, so they do not need mkfs to
	// succeed; a no-op runner keeps them independent of mkfs.ext4's presence
	// while cp still writes the clone.
	store.run = func(_ context.Context, name string, args ...string) error {
		if name != "cp" {
			return nil
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, []byte("clone"), 0o644)
	}
	store.cloner = NewCloner(store.run)
	return store
}

// ==== from build_failure_test.go ====
// layerFailures is a fixtureSource wrapper that fails one layer index, so a
// build can be stopped halfway with the layers before it already applied.
//
// It is the mutation seam for TestAFailedBuildLeavesNoTreeBehind: an
// implementation that applies layers straight into the final tree leaves those
// earlier layers there, and the next build adopts them.
type layerFailures struct {
	inner *fixtureSource
	fail  int
}

func (l *layerFailures) pull(ctx context.Context, ref image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	cfg, blobs, err := l.inner.pull(ctx, ref)
	if err != nil {
		return cfg, nil, err
	}
	out := make([]registry.LayerBlob, len(blobs))
	for i, b := range blobs {
		i, b := i, b
		out[i] = registry.LayerBlob{Index: b.Index, Read: func() ([]byte, error) {
			if i == l.fail {
				return nil, fmt.Errorf("injected layer %d failure", i)
			}
			return b.Read()
		}}
	}
	return cfg, out, nil
}

// failLayer makes every later build of this store fail layer index. It must be
// installed through store.source; the store reads that field once per build.
func (s *Store) failLayer(src *fixtureSource, index int) error {
	if s == nil || src == nil {
		return errors.New("failLayer: nil store or source")
	}
	s.source = &layerFailures{inner: src, fail: index}
	return nil
}

// clearFailLayer documents that the source was already replaced: installing a
// plain fixture source through store.source is what removes the failure.
func (s *Store) clearFailLayer() {}

// ==== from layout_test.go ====
// This file pins the artifact root's NAMESPACE LAYOUT.
//
// The cache key of a ref and the directory of a sandbox clone used to be two
// interpretations of the same client-chosen string in one tree:
//
//	cached image   <Root>/<sanitiseSlug(ref)>   ("alpine_3.20")
//	sandbox clone  <Root>/<sandboxID>/          (also "alpine_3.20")
//
// sanitiseSlug maps '/', ':' and '@' to '_', and a sandbox id may at the API
// layer contain '_', so a client that named a sandbox after a cached ref's key
// put its own clone INSIDE that image's directory — and Stop -> Discard
// RemoveAll'd the tree, destroying a cached image every other sandbox boots from.
// The fix is not a denylist over ids (an unbounded input); it is two disjoint
// subtrees under the root, so no client-chosen string can ever reach the image
// tree.
//
// The exploit spelling never had to be a '_' name: the KEY is what the cache
// directory is called, so ANY id equal to that key collides, and separators that
// are both legal id characters and map to each other are enough. NOTE that '_' is
// legal in domain's id alphabet (domain/sandbox.go:193-207) but the jailer
// refuses it ("Invalid char (_)"), so the tests here use '.' and '-' — the
// characters the jailer and the id charset both accept — to stay on the path a
// real create takes.
//
// The tests below assert the layout through behaviour (where the files land,
// what Discard and Release remove) and through the two accessor helpers, never
// by re-deriving the key.
