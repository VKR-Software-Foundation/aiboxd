package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/adapters/outbound/artifacts/testkit"
)

func containsText(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A sandbox writable is a cp --reflink=always clone. When the filesystem
// cannot reflink, the cloner removes any partial destination and falls back
// explicitly to cp --reflink=never; a failing fallback surfaces
// ErrReflinkUnsupported and the fallback error.

func writeSource(t *testing.T, root string) string {
	t.Helper()
	src := filepath.Join(root, "base.ext4")
	if err := os.WriteFile(src, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func unsupportedReflinkError(name string, args []string) error {
	return &runner.CommandError{
		Name:   name,
		Args:   args,
		Stderr: "cp: failed to clone '" + args[len(args)-1] + "': Operation not supported",
		Err:    testkit.ErrFakeExit1,
	}
}

func TestCloneUsesReflink(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")

	var argv [][]string
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		argv = append(argv, append([]string{name}, args...))
		return nil
	})

	if err := c.Clone(context.Background(), src, dst); err != nil {
		t.Fatalf("clone: %v", err)
	}
	if len(argv) != 1 {
		t.Fatalf("cp invocations = %d (%v), want 1", len(argv), argv)
	}
	want := []string{"cp", "--reflink=always", src, dst}
	if !testkit.EqualStrings(argv[0], want) {
		t.Errorf("cp argv = %q, want %q: --reflink=always must be passed", argv[0], want)
	}
}

// TestCloneFallsBackToFullCopyWhenReflinkUnsupported drives the fallback:
// after cp --reflink=always reports an unsupported filesystem, any partial
// destination is removed BEFORE cp --reflink=never runs, and the fallback copy
// is the one that succeeds.
func TestCloneFallsBackToFullCopyWhenReflinkUnsupported(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")

	var argv [][]string
	var dstExistedDuringFallback bool
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		argv = append(argv, append([]string{name}, args...))
		if args[0] == "--reflink=always" {
			// cp may leave a partial destination before reporting the failure.
			if err := os.WriteFile(dst, []byte("partial"), 0o644); err != nil {
				t.Fatal(err)
			}
			return unsupportedReflinkError(name, args)
		}
		_, statErr := os.Stat(dst)
		dstExistedDuringFallback = statErr == nil
		return os.WriteFile(dst, []byte("full copy"), 0o644)
	})

	if err := c.Clone(context.Background(), src, dst); err != nil {
		t.Fatalf("clone with fallback: %v", err)
	}
	if len(argv) != 2 {
		t.Fatalf("cp invocations = %d (%v), want 2 (always then never)", len(argv), argv)
	}
	wantAlways := []string{"cp", "--reflink=always", src, dst}
	if !testkit.EqualStrings(argv[0], wantAlways) {
		t.Errorf("first cp argv = %q, want %q", argv[0], wantAlways)
	}
	wantNever := []string{"cp", "--reflink=never", src, dst}
	if !testkit.EqualStrings(argv[1], wantNever) {
		t.Errorf("fallback cp argv = %q, want %q", argv[1], wantNever)
	}
	if dstExistedDuringFallback {
		t.Error("partial destination existed when cp --reflink=never ran: it must be removed before the fallback")
	}
	if got, err := os.ReadFile(dst); err != nil || string(got) != "full copy" {
		t.Errorf("destination after fallback = %q (err=%v), want the full copy", got, err)
	}
}

// TestCloneFallbackFailureReturnsNamedErrorAndRemovesPartial: when the
// fallback also fails, the error still satisfies errors.Is(...,
// ErrReflinkUnsupported), wraps the fallback error, and no partial destination
// survives.
func TestCloneFallbackFailureReturnsNamedErrorAndRemovesPartial(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")
	fallbackErr := errors.New("fallback cp failed: no space left on device")

	var argv [][]string
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		argv = append(argv, append([]string{name}, args...))
		if args[0] == "--reflink=always" {
			return unsupportedReflinkError(name, args)
		}
		if err := os.WriteFile(dst, []byte("partial fallback"), 0o644); err != nil {
			t.Fatal(err)
		}
		return fallbackErr
	})

	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone with failing fallback = nil, want an error")
	}
	if !errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Errorf("error %v does not satisfy errors.Is(..., disk.ErrReflinkUnsupported)", err)
	}
	if !errors.Is(err, fallbackErr) {
		t.Errorf("error %v does not wrap the fallback failure %v", err, fallbackErr)
	}
	if len(argv) != 2 {
		t.Errorf("cp invocations = %d (%v), want 2 (always then never)", len(argv), argv)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Error("a partial destination survived a failed fallback")
	}
}

// TestCloneDoesNotFallBackOnUnrelatedError: a cp failure that is not about
// reflink support (an I/O error, missing source) must not trigger the full-copy
// fallback.
func TestCloneDoesNotFallBackOnUnrelatedError(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")

	var argv [][]string
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		argv = append(argv, append([]string{name}, args...))
		return &runner.CommandError{
			Name:   name,
			Args:   args,
			Stderr: "cp: error reading '" + src + "': Input/output error",
			Err:    testkit.ErrFakeExit1,
		}
	})

	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone with an I/O error = nil, want the cp failure")
	}
	if errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Errorf("an unrelated cp error was classified as unsupported reflink: %v", err)
	}
	if len(argv) != 1 {
		t.Errorf("cp invocations = %d (%v), want 1: a non-reflink error must not trigger fallback", len(argv), argv)
	}
}

// TestCloneFallsBackOnCloneInvalidArgument: a cp clone diagnostic reporting
// Invalid argument for the clone itself is an unsupported-reflink failure.
func TestCloneFallsBackOnCloneInvalidArgument(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")
	var calls [][]string
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		calls = append(calls, append([]string{name}, args...))
		if args[0] == "--reflink=always" {
			return &runner.CommandError{
				Name:   name,
				Args:   args,
				Stderr: "cp: failed to clone '" + dst + "': Invalid argument",
				Err:    testkit.ErrFakeExit1,
			}
		}
		return nil
	})
	if err := c.Clone(context.Background(), src, dst); err != nil {
		t.Fatalf("clone: %v", err)
	}
	if len(calls) != 2 {
		t.Errorf("cp invocations = %d (%v), want 2 (always then never)", len(calls), calls)
	}
}

// TestCloneDoesNotFallBackWhenStderrMentionsReflinkOutsideCloneDiagnostic: a
// path containing "reflink" in an unrelated cp error must not be classified as
// an unsupported filesystem.
func TestCloneDoesNotFallBackWhenStderrMentionsReflinkOutsideCloneDiagnostic(t *testing.T) {
	root := filepath.Join(t.TempDir(), "reflink-dir")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeSource(t, root)
	dst := filepath.Join(root, "reflink-clone.ext4")
	var calls int
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		calls++
		return &runner.CommandError{
			Name:   name,
			Args:   args,
			Stderr: "cp: cannot stat '" + src + "': No such file or directory",
			Err:    testkit.ErrFakeExit1,
		}
	})
	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone with an unrelated error = nil, want the cp failure")
	}
	if errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Errorf("a path mentioning reflink was classified as unsupported reflink: %v", err)
	}
	if calls != 1 {
		t.Errorf("cp invocations = %d, want 1: an unrelated error must not trigger fallback", calls)
	}
}

// TestCloneDoesNotFallBackOnUnrelatedInvalidArgument: Invalid argument outside
// a clone diagnostic (e.g. a read error) is not evidence the filesystem cannot
// reflink.
func TestCloneDoesNotFallBackOnUnrelatedInvalidArgument(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")
	var calls int
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		calls++
		return &runner.CommandError{
			Name:   name,
			Args:   args,
			Stderr: "cp: error reading '" + src + "': Invalid argument",
			Err:    testkit.ErrFakeExit1,
		}
	})
	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone with an unrelated Invalid argument = nil, want the cp failure")
	}
	if errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Errorf("an unrelated Invalid argument was classified as unsupported reflink: %v", err)
	}
	if calls != 1 {
		t.Errorf("cp invocations = %d, want 1: an unrelated error must not trigger fallback", calls)
	}
}

// TestCloneDoesNotFallBackOnNonUnsupportedCloneError: a clone diagnostic whose
// errno is not unsupported/invalid argument is a real failure, not a reflink
// capability signal.
func TestCloneDoesNotFallBackOnNonUnsupportedCloneError(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")
	var calls int
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		calls++
		return &runner.CommandError{
			Name:   name,
			Args:   args,
			Stderr: "cp: failed to clone '" + dst + "': Input/output error",
			Err:    testkit.ErrFakeExit1,
		}
	})
	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone with an I/O error = nil, want the cp failure")
	}
	if errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Errorf("an I/O clone error was classified as unsupported reflink: %v", err)
	}
	if calls != 1 {
		t.Errorf("cp invocations = %d, want 1: an I/O error must not trigger fallback", calls)
	}
}

// TestCloneReportsPartialRemovalFailureAfterFailedFallback: when the fallback
// fails and the partial destination cannot be removed, the removal failure is
// reported instead of silently ignored.
func TestCloneReportsPartialRemovalFailureAfterFailedFallback(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")
	fallbackErr := errors.New("fallback cp failed")
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		if args[0] == "--reflink=always" {
			return unsupportedReflinkError(name, args)
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, "keep"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return fallbackErr
	})
	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone = nil, want an error")
	}
	if !errors.Is(err, disk.ErrReflinkUnsupported) || !errors.Is(err, fallbackErr) {
		t.Errorf("error %v must wrap both ErrReflinkUnsupported and the fallback error", err)
	}
	if !containsText(err.Error(), "remove partial destination") {
		t.Errorf("error %v does not report the failed partial-destination removal", err)
	}
	if _, statErr := os.Stat(dst); statErr != nil {
		t.Errorf("expected the unremovable partial destination to remain: %v", statErr)
	}
}

// TestCloneFailsWhenPartialDestinationCannotBeRemoved: removing the partial
// destination is a real failure, not something to ignore; the fallback must not
// run when the destination could not be removed.
func TestCloneFailsWhenPartialDestinationCannotBeRemoved(t *testing.T) {
	root := t.TempDir()
	src := writeSource(t, root)
	dst := filepath.Join(root, "clone.ext4")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	calls := 0
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		calls++
		return unsupportedReflinkError(name, args)
	})

	err := c.Clone(context.Background(), src, dst)
	if err == nil {
		t.Fatal("clone succeeded although the partial destination could not be removed")
	}
	if calls != 1 {
		t.Errorf("cp invocations = %d, want 1: the fallback must not run when removing the partial destination fails", calls)
	}
	if !errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Errorf("error %v does not satisfy errors.Is(..., disk.ErrReflinkUnsupported)", err)
	}
}
