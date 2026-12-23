package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/adapters/outbound/artifacts/testkit"
	"aiboxd/internal/domain/sandbox"
)

// TestClonePreservedReflinksSourceSnapshotIntoNewSandbox pins the fork disk
// primitive: a new sandbox's writable is reflinked from the SOURCE sandbox's
// preserved snapshot.ext4, through the Cloner seam, and the source's own
// directory is left exactly as it was.
func TestClonePreservedReflinksSourceSnapshotIntoNewSandbox(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	src := h.seedPreserved(t, "sb-src", "source disk")
	// The source may also still have a writable in its directory (a Failed
	// sandbox, or a resume that died). The fork clones the PRESERVED disk, never
	// the live writable, and must not touch it.
	srcWritable := h.seedWritable(t, "sb-src", "live writable that must not be cloned")
	control := h.seedPreserved(t, "sb-other", "bystander")
	h.setRun(t, recordingCopyRun(t, h))

	art := sandbox.Artifact{
		KernelPath: "/opt/kata/vmlinux.container",
		RootFSPath: "/opt/kata/p1.erofs",
		ImagePath:  "/cache/alpine/rootfs.ext4",
	}
	got, err := h.store.ClonePreserved(ctx, art, "sb-src", "sb-fork")
	if err != nil {
		t.Fatalf("ClonePreserved: %v", err)
	}
	wantDst := filepath.Join(h.sandboxDir("sb-fork"), "artifact.ext4")
	if got.WritablePath != wantDst {
		t.Fatalf("ClonePreserved WritablePath = %q, want %q", got.WritablePath, wantDst)
	}
	// The boot paths and image ref are echoed: the fork boots the same guest and
	// kernel the materialised artifact named.
	if got.KernelPath != art.KernelPath || got.RootFSPath != art.RootFSPath || got.ImagePath != art.ImagePath {
		t.Errorf("ClonePreserved changed the artifact's boot paths: got %+v, want %+v", got, art)
	}
	if len(h.cpCalls) != 1 {
		t.Fatalf("cp invocations = %d (%v), want exactly one reflink through the Cloner",
			len(h.cpCalls), h.cpCalls)
	}
	argv := h.cpCalls[0]
	if len(argv) != 4 || argv[1] != "--reflink=always" || argv[2] != src || argv[3] != wantDst {
		t.Fatalf("cp argv = %q, want cp --reflink=always %s %s", argv, src, wantDst)
	}
	if got := readPreservedFile(t, wantDst); got != "source disk" {
		t.Errorf("fork writable = %q, want the source preserved disk's bytes %q", got, "source disk")
	}
	// The destination is a WRITABLE, not a second preserved disk.
	if fileExists(t, filepath.Join(h.sandboxDir("sb-fork"), "snapshot.ext4")) {
		t.Error("ClonePreserved created a snapshot.ext4 in the fork's directory: the destination is a writable")
	}
	// The source's preserved disk is the SOURCE and must survive untouched, as
	// must its live writable and every other sandbox.
	if !fileExists(t, src) {
		t.Fatalf("%q is gone after ClonePreserved: the source must keep its preserved disk", src)
	}
	if got := readPreservedFile(t, src); got != "source disk" {
		t.Errorf("source snapshot = %q, want it unchanged", got)
	}
	if got := readPreservedFile(t, srcWritable); got != "live writable that must not be cloned" {
		t.Errorf("source writable = %q, want it unchanged", got)
	}
	if got := readPreservedFile(t, control); got != "bystander" {
		t.Errorf("sb-other's preserved disk = %q: ClonePreserved touched another sandbox", got)
	}
}

// TestClonePreservedKeepsSourceForkableRepeatedly: a fork consumes nothing, so
// two forks from one source each get their own writable and the source remains
// resumable.
func TestClonePreservedKeepsSourceForkableRepeatedly(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	src := h.seedPreserved(t, "sb-src", "shared base")
	h.setRun(t, recordingCopyRun(t, h))

	art := sandbox.Artifact{ImagePath: "/cache/alpine/rootfs.ext4"}
	first, err := h.store.ClonePreserved(ctx, art, "sb-src", "sb-fork-1")
	if err != nil {
		t.Fatalf("first ClonePreserved: %v", err)
	}
	second, err := h.store.ClonePreserved(ctx, art, "sb-src", "sb-fork-2")
	if err != nil {
		t.Fatalf("second ClonePreserved: %v", err)
	}
	if first.WritablePath == second.WritablePath {
		t.Fatalf("both forks got writable %q: each fork needs its own disk", first.WritablePath)
	}
	for _, p := range []string{first.WritablePath, second.WritablePath} {
		if got := readPreservedFile(t, p); got != "shared base" {
			t.Errorf("fork writable %q = %q, want the source's bytes", p, got)
		}
	}
	if !fileExists(t, src) {
		t.Fatalf("%q is gone after two forks: the source must remain forkable and resumable", src)
	}
	if got := readPreservedFile(t, src); got != "shared base" {
		t.Errorf("source snapshot = %q, want it unchanged after two forks", got)
	}
}

// TestClonePreservedRefusesMissingSourceSnapshot: only a PRESERVED disk is a
// fork source. A sandbox with no preserved disk — never stopped, or stopped with
// its disk discarded — is refused before anything is created, and a live
// writable is never cloned.
func TestClonePreservedRefusesMissingSourceSnapshot(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	art := sandbox.Artifact{ImagePath: "/cache/alpine/rootfs.ext4"}

	// A sandbox with a live writable and NO preserved snapshot: a fork must not
	// clone the running disk.
	live := h.seedWritable(t, "sb-live", "live disk")
	_, err := h.store.ClonePreserved(ctx, art, "sb-live", "sb-fork")
	if err == nil {
		t.Fatal("ClonePreserved from a sandbox with no preserved disk = nil error, want a refusal")
	}
	if !strings.Contains(err.Error(), "no preserved disk") {
		t.Errorf("ClonePreserved error = %v, want it to name the missing preserved disk", err)
	}
	if !fileExists(t, live) {
		t.Fatalf("%q is gone after the refused fork: the live writable must be untouched", live)
	}
	if fileExists(t, filepath.Join(h.sandboxDir("sb-fork"), "artifact.ext4")) {
		t.Error("a fork writable was created from a sandbox with no preserved disk")
	}

	// An id that escapes its tree is refused for BOTH sides.
	h.seedPreserved(t, "sb-src", "disk")
	for _, tc := range []struct{ source, dest string }{
		{"..", "sb-fork"},
		{"sb-src", "../escape"},
	} {
		if _, err := h.store.ClonePreserved(ctx, art, tc.source, tc.dest); err == nil {
			t.Errorf("ClonePreserved(%q, %q) = nil error, want a validation refusal", tc.source, tc.dest)
		}
	}
}

// TestClonePreservedSurfacesReflinkFallbackFailure: the fork clone uses the same
// Cloner seam as Writable/Reopen, so a filesystem that cannot reflink falls back
// explicitly to a full copy and, when that fails too, reports
// ErrReflinkUnsupported and leaves no partial destination behind.
func TestClonePreservedSurfacesReflinkFallbackFailure(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedPreserved(t, "sb-src", "disk")

	var fallbackArgv [][]string
	h.setRun(t, func(_ context.Context, name string, args ...string) error {
		fallbackArgv = append(fallbackArgv, append([]string{name}, args...))
		if args[0] == "--reflink=always" {
			return &runner.CommandError{Name: name, Args: args, Stderr: "Operation not supported", Err: testkit.ErrFakeExit1}
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte("partial fallback"), 0o644); err != nil {
			return err
		}
		return &runner.CommandError{Name: name, Args: args, Stderr: "No space left on device", Err: testkit.ErrFakeExit1}
	})

	_, err := h.store.ClonePreserved(ctx, sandbox.Artifact{ImagePath: "/cache/alpine/rootfs.ext4"}, "sb-src", "sb-fork")
	if !errorsIsReflink(err) {
		t.Fatalf("ClonePreserved with a failing reflink fallback = %v, want ErrReflinkUnsupported", err)
	}
	if len(fallbackArgv) != 2 || fallbackArgv[0][1] != "--reflink=always" || fallbackArgv[1][1] != "--reflink=never" {
		t.Fatalf("cp argv = %q, want --reflink=always then --reflink=never fallback", fallbackArgv)
	}
	if fileExists(t, filepath.Join(h.sandboxDir("sb-fork"), "artifact.ext4")) {
		t.Error("a partial fork writable survived a failed reflink fallback")
	}
	if !fileExists(t, filepath.Join(h.sandboxDir("sb-src"), "snapshot.ext4")) {
		t.Error("the source's preserved disk is gone after a failed fork")
	}
}
