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
// reflink AND the explicit full-copy fallback also fails. The fallback is loud,
// not silent: cp --reflink=always is tried first so a reflink-capable filesystem
// never copies, and only an unsupported-reflink failure triggers the
// cp --reflink=never retry.
var ErrReflinkUnsupported = errors.New("artifact filesystem does not support reflink")

// clone gives one sandbox its own writable artifact, at metadata cost when the
// filesystem supports reflink.
//
// --reflink=always is tried first: it makes cp FAIL rather than silently fall
// back to a full copy when the filesystem cannot reflink. On that specific
// failure the partial destination is removed and an explicit, operator-visible
// cp --reflink=never retry runs; if the retry also fails the error wraps
// ErrReflinkUnsupported and the fallback error. Non-reflink cp failures (missing
// source, permissions, I/O) never trigger the fallback.
//
// This is exposed for the runtime-side caller that materialises per-sandbox
// disks; Materialize itself returns a shared, cached artifact and cannot mint a
// per-sandbox path.
func (c *Cloner) clone(ctx context.Context, src, dst string) error {
	if err := c.run(ctx, "cp", "--reflink=always", src, dst); err != nil {
		if !isReflinkUnsupported(err) {
			return fmt.Errorf("clone %s -> %s: %w", src, dst, err)
		}
		if rmErr := os.Remove(dst); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return fmt.Errorf("%w: %s -> %s: remove partial destination before full-copy fallback: %w",
				ErrReflinkUnsupported, src, dst, rmErr)
		}
		if fbErr := c.run(ctx, "cp", "--reflink=never", src, dst); fbErr != nil {
			if rmErr := os.Remove(dst); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return fmt.Errorf("%w: %s -> %s: reflink unsupported (%v); full-copy fallback failed: %w; remove partial destination: %v",
					ErrReflinkUnsupported, src, dst, err, fbErr, rmErr)
			}
			return fmt.Errorf("%w: %s -> %s: reflink unsupported (%v); full-copy fallback failed: %w",
				ErrReflinkUnsupported, src, dst, err, fbErr)
		}
		return nil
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

// Clone copies src to dst with cp --reflink=always, falling back explicitly to
// cp --reflink=never after removing any partial destination when the filesystem
// cannot reflink. A failed fallback wraps ErrReflinkUnsupported.
func (c *Cloner) Clone(ctx context.Context, src, dst string) error { return c.clone(ctx, src, dst) }

// isReflinkUnsupported reports whether cp failed because the filesystem cannot
// reflink, rather than for any other reason (missing source, permissions).
func isReflinkUnsupported(err error) bool {
	var ce interface{ StderrText() string }
	if !errors.As(err, &ce) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(ce.StderrText()))
	if strings.Contains(low, "failed to clone") {
		return strings.Contains(low, "operation not supported") ||
			strings.Contains(low, "invalid argument")
	}
	return low == "operation not supported"
}

// Writable mints one sandbox's writable disk from the image artifact.
//
// The layout is <Root>/sandboxes/<sandboxID>/artifact.ext4: one directory per
// sandbox, which is what makes Discard a directory removal rather than a hunt.
// It is under the SANDBOX subtree, never the image subtree, so no choice of
// sandbox id can make a clone land among cached images (see layout.ImageRoot).
// The clone is a reflink (cp --reflink=always, via Cloner), so a 64 MiB image
// costs metadata rather than 64 MiB per sandbox — and when the filesystem cannot
// reflink the Cloner falls back explicitly to a full copy, failing with
// ErrReflinkUnsupported if that fallback also fails.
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

// Purge removes everything the store holds for sandboxID: the whole
// sandboxes/<sandboxID> directory, including a preserved snapshot.ext4.
//
// It is the DELETE-SANDBOX cleanup, not the create-failure cleanup: Discard is
// the create-failure verb and must never be called on a preserved sandbox, so
// delete uses this verb instead. A missing directory is success, and an id that
// is not a usable path component is refused rather than traversed.
func Purge(_ context.Context, root, sandboxID string) error {
	if err := layout.ValidateSandboxDirName(sandboxID); err != nil {
		return err
	}
	if err := os.RemoveAll(layout.SandboxDir(root, sandboxID)); err != nil {
		return fmt.Errorf("artifacts: purge sandbox %s: %w", sandboxID, err)
	}
	return nil
}
