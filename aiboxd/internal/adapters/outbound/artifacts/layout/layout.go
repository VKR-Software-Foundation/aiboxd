// Package layout names where an artifact lives under the store's root.
//
// The root is split into disjoint SUBTREES rather than a flat directory, and
// that is the whole safety property: a cached image lives only under images/, a
// per-sandbox clone only under sandboxes/ and a retained snapshot only under
// snapshots/. No client-chosen string can reach another tree, because the tree
// is chosen by which operation is running, not by the value.
//
// The previous layout put both directly under Root:
//
//	cached image   <Root>/<sanitiseSlug(ref)>   e.g. <Root>/alpine_3.20
//	sandbox clone  <Root>/<sandboxID>/         e.g. <Root>/alpine_3.20/artifact.ext4
//
// and the sandbox id is CLIENT-SUPPLIED (handlers/sandbox_create.go:51-56 passes the
// create request's name straight through; domain/sandbox/model/ids.go:32,43-77 allows
// [A-Za-z0-9.-]). So a client that named a sandbox after a cached ref's key made
// Writable write its clone INSIDE the cached image's directory, and Stop ->
// Discard RemoveAll'd the whole thing: one unauthenticated request destroyed a
// cached image every other sandbox boots from.
//
// Validating ids against "looks like a ref" would be a denylist over an
// unbounded input — the id may be any legal id, and tomorrow's ref scope adds
// new spellings. Separating the trees is a structural property that holds for
// every id, present and future.
package layout

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"aiboxd/internal/shared/image"
)

// The three subtrees under Root. They are separate NAMESPACES, and that is the
// whole safety property (see the package comment).
const (
	imageTreeName   = "images"
	sandboxTreeName = "sandboxes"
	// SnapshotTreeName is the third subtree under Root: the per-SNAPSHOT disks.
	//
	// It is separate from the sandbox subtree for the same structural reason the
	// image subtree is: a sandbox id and a snapshot id are both client-supplied
	// strings, and a snapshot outlives the sandbox that made it. Keeping "a
	// running sandbox's writable" and "a retained snapshot" in different trees
	// is what lets the sweep remove a sandbox directory on the strength of the
	// sandbox live set without ever being asked about snapshots.
	SnapshotTreeName = "snapshots"
)

// Per-sandbox file names. They are NOT interchangeable: artifact.ext4 is the
// transient writable the VMM boots as vdb, and snapshot.ext4 is the preserved
// copy a later resume reflinks back into artifact.ext4.
const (
	WritableFileName = "artifact.ext4"
	SnapshotFileName = "snapshot.ext4"
)

// ImageRoot is the ONLY directory a cached image is written under.
func ImageRoot(root string) string { return filepath.Join(root, imageTreeName) }

// SandboxRoot is the ONLY directory a per-sandbox clone is written under.
func SandboxRoot(root string) string { return filepath.Join(root, sandboxTreeName) }

// SnapshotRoot is the ONLY directory a retained snapshot is written under.
func SnapshotRoot(root string) string { return filepath.Join(root, SnapshotTreeName) }

// SandboxDir is one sandbox's own subtree. Discard removes exactly this.
func SandboxDir(root, sandboxID string) string {
	return filepath.Join(SandboxRoot(root), sandboxID)
}

// SnapshotDir is one snapshot's own subtree. The sweep removes exactly this for
// a snapshot no live set names.
func SnapshotDir(root, snapshotID string) string {
	return filepath.Join(SnapshotRoot(root), snapshotID)
}

// WritablePath is sandboxID's mutable disk, in the SANDBOX subtree.
func WritablePath(root, sandboxID string) string {
	return filepath.Join(SandboxDir(root, sandboxID), WritableFileName)
}

// PreservedPath is sandboxID's preserved disk, also in the sandbox subtree: a
// preserve is the sandbox's own transition (writable -> preserved), not yet a
// retained snapshot.
func PreservedPath(root, sandboxID string) string {
	return filepath.Join(SandboxDir(root, sandboxID), SnapshotFileName)
}

// ArtifactDir is the cached artifact's directory for ref.
func ArtifactDir(root string, ref image.ImageRef) string {
	return filepath.Join(ImageRoot(root), CacheKey(ref))
}

// SanitiseSlug turns a ref into a readable path component for humans. It is NOT
// the cache key: it is not injective ("a/b:1" and "a_b:1" both become "a_b_1"),
// which is exactly why CacheKey appends a hash of the full ref.
//
// Every byte that is not [a-z0-9._-] becomes '_', and the result is bounded, so
// the component is always a legal, short directory name. Uppercase is folded to
// lowercase only for the SLUG; the hash is taken over the exact ref string, so
// folding cannot merge two refs into one directory.
func SanitiseSlug(ref image.ImageRef) string {
	s := ref.String()
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			b.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
		default:
			b.WriteByte('_')
		}
	}
	slug := strings.Trim(b.String(), "._-")
	if slug == "" {
		slug = "ref"
	}
	if len(slug) > slugMaxLen {
		slug = strings.TrimRight(slug[:slugMaxLen], "._-")
		if slug == "" {
			slug = "ref"
		}
	}
	return slug
}

// slugMaxLen bounds the readable part. A ref's lengthy part is its digest
// ("@sha256:<64 hex>"), which adds nothing a human needs to read once the hash
// is present; the directory name stays well under any NAME_MAX.
const slugMaxLen = 64

// CacheKey is the artifact subdirectory name for ref, and it is INJECTIVE: two
// different refs never share a directory, and the same ref always produces the
// same one.
//
// The shape is "<readable slug>-<hash of the full ref>". The slug makes the tree
// debuggable (`ls images/` reads like the refs it holds); the hash is what makes
// it injective, which the old '_' mapping was not — that mapping folded "a/b:1"
// and "a_b:1" to the same "a_b_1", so two distinct images shared one rootfs/ and
// a sandbox could boot another image's filesystem.
//
// The hash is SHA-256 of the EXACT ref string (image.ImageRef.String(), which
// is the canonical form), truncated to 16 hex characters (64 bits). At the
// handful of images a host caches, a 64-bit collision is not a practical
// concern, and the length is fixed so a bounded slug plus this suffix is always a
// bounded name.
func CacheKey(ref image.ImageRef) string {
	sum := sha256.Sum256([]byte(ref.String()))
	return SanitiseSlug(ref) + "-" + hex.EncodeToString(sum[:])[:cacheHashLen]
}

// cacheHashLen is how many hex characters of the ref's digest the key carries.
const cacheHashLen = 16

// ValidateSandboxDirName keeps a sandbox id usable as ONE path component under
// the sandbox subtree.
//
// The id comes from the create command, and the writable/discard paths are built
// from it. "." and ".." would resolve to the subtree root and to its parent —
// Discard would then RemoveAll the whole sandbox subtree, taking every other
// sandbox's clone with it. The separator checks are belt and braces for the same
// reason: an id containing '/' escapes its directory.
//
// Note what this function does NOT do: it does not try to decide whether an id
// "looks like" an image ref. Ids and refs are not disambiguated by spelling; they
// are kept apart by living in different subtrees.
func ValidateSandboxDirName(id string) error {
	if id == "" {
		return errors.New("artifacts: empty sandbox id")
	}
	if id == "." || id == ".." {
		return fmt.Errorf("artifacts: sandbox id %q is not a usable directory name", id)
	}
	if strings.ContainsAny(id, `/\`) {
		return fmt.Errorf("artifacts: sandbox id %q contains a path separator", id)
	}
	return nil
}

// ValidateSnapshotDirName keeps a snapshot id usable as ONE path component under
// the snapshot subtree.
//
// It SHARES the sandbox validator rather than duplicating the separator and
// dot-entry rules: those are the rules that make a joined path stay put, and two
// copies would drift the day one gained a rule.
//
// The one addition is the same charset the domain allows for a snapshot id
// (SnapshotIDCharset = [A-Za-z0-9.-]), plus '_' for the ids the fake generator
// mints. A snapshot id becomes a directory the sweep keeps by name, so a name
// with a control byte or a space can never be produced by the generator and
// would only ever reach this function as a forged path.
func ValidateSnapshotDirName(id string) error {
	if err := ValidateSandboxDirName(id); err != nil {
		return err
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			continue
		default:
			return fmt.Errorf("artifacts: snapshot id %q contains %q, outside [A-Za-z0-9._-]", id, c)
		}
	}
	return nil
}

// SnapshotPath returns one snapshot's directory after REFUSING an id that would
// not stay inside the snapshot tree.
//
// It is the call site of ValidateSnapshotDirName, on purpose: a validator with no
// caller is a comment, and the tree it protects is the one a sweep deletes by
// listing it. Every current snapshot comes from the id generator, so this refuses
// nothing today — it makes the next caller (a restore of a client-supplied id)
// safe by construction.
func SnapshotPath(root, snapshotID string) (string, error) {
	if err := ValidateSnapshotDirName(snapshotID); err != nil {
		return "", err
	}
	return SnapshotDir(root, snapshotID), nil
}
