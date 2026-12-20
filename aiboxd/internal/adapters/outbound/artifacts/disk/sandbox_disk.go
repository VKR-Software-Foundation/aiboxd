// Package disk mints a sandbox's writable disk as a reflink of the cached
// image, and removes it again.
package disk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/domain/sandbox"
)

// ErrReflinkUnsupported is returned when the destination filesystem cannot
// reflink. It is a NAMED error on purpose: cloning must fail loudly rather than
// silently falling back to a full copy of a 64 MiB artifact per sandbox
// (demo/cmd/reflink/main.go:62-65 treats a cp failure as fatal for the same
// reason).
var ErrReflinkUnsupported = errors.New("artifact filesystem does not support reflink")

// clone gives one sandbox its own writable artifact at metadata cost.
//
// --reflink=always is mandatory: it makes cp FAIL rather than fall back to a
// full copy when the filesystem cannot reflink (demo/cmd/reflink/main.go:62-65
// treats that failure as fatal). A silent fallback would turn a ~1 ms clone of
// 64 MiB into a 64 MiB copy per sandbox.
//
// This is exposed for the runtime-side caller that materialises per-sandbox
// disks; Materialize itself returns a shared, cached artifact and cannot mint a
// per-sandbox path.
func (c *Cloner) clone(ctx context.Context, src, dst string) error {
	if err := c.run(ctx, "cp", "--reflink=always", src, dst); err != nil {
		if isReflinkUnsupported(err) {
			return fmt.Errorf("%w (%s -> %s): %v; put the artifact root on a "+
				"reflink-capable filesystem (btrfs/xfs) — a full copy per sandbox is not "+
				"an acceptable fallback", ErrReflinkUnsupported, src, dst, err)
		}
		return fmt.Errorf("clone %s -> %s: %w", src, dst, err)
	}
	return nil
}

// Cloner is the reflink step. It is separate from the root Store because it is a
// per-sandbox operation, not a per-ref one.
type Cloner struct {
	run runner.Runner
}

// NewCloner returns the reflink step bound to run (runner.Exec when nil).
func NewCloner(r runner.Runner) *Cloner {
	if r == nil {
		r = runner.Exec
	}
	return &Cloner{run: r}
}

// Clone copies src to dst with cp --reflink=always, failing with
// ErrReflinkUnsupported when the destination filesystem cannot reflink.
func (c *Cloner) Clone(ctx context.Context, src, dst string) error { return c.clone(ctx, src, dst) }

// isReflinkUnsupported reports whether cp failed because the filesystem cannot
// reflink, rather than for any other reason (missing source, permissions).
func isReflinkUnsupported(err error) bool {
	var ce interface{ StderrText() string }
	if !errors.As(err, &ce) {
		return false
	}
	low := strings.ToLower(ce.StderrText())
	return strings.Contains(low, "operation not supported") ||
		strings.Contains(low, "invalid argument") ||
		strings.Contains(low, "reflink")
}

// Writable mints one sandbox's writable disk from the image artifact.
//
// The layout is <Root>/sandboxes/<sandboxID>/artifact.ext4: one directory per
// sandbox, which is what makes Discard a directory removal rather than a hunt.
// It is under the SANDBOX subtree, never the image subtree, so no choice of
// sandbox id can make a clone land among cached images (see layout.ImageRoot).
// The clone is a reflink (cp --reflink=always, via Cloner), so a 64 MiB image
// costs metadata rather than 64 MiB per sandbox — and when the filesystem cannot
// reflink it FAILS with ErrReflinkUnsupported instead of quietly copying.
//
// It is a no-op with an error when art carries no image: cloning "" would either
// be refused by cp or, worse, produce a missing path the VMM then rejects with
// a message about the drive rather than about the store.
func Writable(ctx context.Context, root string, cloner *Cloner, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return sandbox.Artifact{}, err
	}
	if art.ImagePath == "" {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: %s has no ImagePath to clone a writable from", art.Ref)
	}
	dst := layout.WritablePath(root, sandboxID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: create %s: %w", filepath.Dir(dst), err)
	}
	if err := cloner.Clone(ctx, art.ImagePath, dst); err != nil {
		return sandbox.Artifact{}, fmt.Errorf("artifacts: writable for %s: %w", sandboxID, err)
	}
	art.WritablePath = dst
	return art, nil
}

// Discard removes the writable Writable created for sandboxID.
//
// IT IS THE CREATE-FAILURE CLEANUP ONLY, and that is now a safety requirement,
// not just a description: it removes the whole sandboxes/<sandboxID> directory,
// because Writable creates exactly that directory and nothing else may live
// there. But a PRESERVED sandbox's snapshot.ext4 lives in that same directory, so
// calling Discard for a sandbox whose disk was Preserved deletes the preserved
// disk. Never call it on a preserved sandbox directory: resume-failure cleanup
// is DiscardWritable, which removes only artifact.ext4.
//
// It is still the right verb for the create path — a create that fails after
// Writable has nothing to preserve, and a successful create never calls it.
// Because the directory is under the sandbox subtree it CANNOT reach a cached
// image, whatever the id. Release cannot do this: it is per ref, and a successful
// create never calls it, so a stopped sandbox's clone would leak ~64 MiB for the
// life of the deployment.
//
// A missing directory is success: the caller is the stop path, which must be
// able to run for a sandbox that never got a writable (a create that failed
// before Writable, or a sandbox stopped twice).
func Discard(_ context.Context, root, sandboxID string) error {
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return err
	}
	if err := os.RemoveAll(layout.SandboxDir(root, sandboxID)); err != nil {
		return fmt.Errorf("artifacts: discard writable for %s: %w", sandboxID, err)
	}
	return nil
}
