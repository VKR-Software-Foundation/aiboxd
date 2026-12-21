package tests

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/statuscmd"
)

// fakeProcFd writes a fake /proc/<pid>/fd/<fd> symlink and its fdinfo flags
// line under root, so lockHolder's write-fd filter is exercised without the
// host's real /proc.
func fakeProcFd(t *testing.T, root string, pid int, fd, target, flags string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	fdDir := filepath.Join(dir, "fd")
	fdinfoDir := filepath.Join(dir, "fdinfo")
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatalf("mkdir fake fd dir: %v", err)
	}
	if err := os.MkdirAll(fdinfoDir, 0o755); err != nil {
		t.Fatalf("mkdir fake fdinfo dir: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(fdDir, fd)); err != nil {
		t.Fatalf("symlink fake fd: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fdinfoDir, fd),
		[]byte("pos:\t0\nflags:\t"+flags+"\n"), 0o644); err != nil {
		t.Fatalf("write fake fdinfo: %v", err)
	}
}

// heldLock takes LOCK_EX on a temp lock file and releases it on cleanup.
func heldLock(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lock")
	held, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	t.Cleanup(func() { held.Close() })
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("take the lock: %v", err)
	}
	return path
}

// TestProbeLockIgnoresReadOnlyOpeners: a process that merely has the lock file
// open read-only (status's own O_RDONLY probe fd included) is not the flock
// holder. The holder is reported unknown rather than falsely named.
func TestProbeLockIgnoresReadOnlyOpeners(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 5151, "0", path, "0100000")
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if !got.UnknownUID {
		t.Fatalf("a read-only opener was reported as the holder: %+v", got)
	}
	if got.PID != 0 {
		t.Fatalf("ProbeLockForTest pid = %d, want 0 (unknown) for a read-only opener", got.PID)
	}
}

// TestProbeLockFindsWriteFdHolder: an O_RDWR fd on the lock path is the holder
// candidate and its pid is reported.
func TestProbeLockFindsWriteFdHolder(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 6161, "3", path, "0100002")
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if got.UnknownUID {
		t.Fatalf("write-fd holder was reported unknown: %+v", got)
	}
	if got.PID != 6161 {
		t.Fatalf("ProbeLockForTest pid = %d, want 6161", got.PID)
	}
}

// fakeProcUnreadableFdDir creates <root>/<pid>/fd as a regular file so
// os.ReadDir on it fails even when the tests run as root.
func fakeProcUnreadableFdDir(t *testing.T, root string, pid int) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir fake proc pid dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fd"), nil, 0o644); err != nil {
		t.Fatalf("write fake unreadable fd entry: %v", err)
	}
}

// TestProbeLockUnreadableFdDirPrefersUnknown: when one readable process has a
// write fd on the lock path but another process's fd dir is unreadable (other
// uid, or hidepid), the readable pid must not be reported as the holder; the
// true holder may be the hidden process.
func TestProbeLockUnreadableFdDirPrefersUnknown(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 111, "0", path, "0100002")
	fakeProcUnreadableFdDir(t, procRoot, 222)
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if !got.UnknownUID {
		t.Fatalf("readable pid reported despite an unreadable fd dir: %+v", got)
	}
	if got.PID != 0 {
		t.Fatalf("ProbeLockForTest pid = %d, want 0 (unknown)", got.PID)
	}
}

// TestProbeLockAmbiguousWriteFdHolders: two readable processes with a write fd
// on the lock path cannot be disambiguated, so the holder is reported unknown.
func TestProbeLockAmbiguousWriteFdHolders(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 111, "0", path, "0100002")
	fakeProcFd(t, procRoot, 222, "0", path, "0100002")
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if !got.UnknownUID {
		t.Fatalf("ambiguous write-fd holders reported as known: %+v", got)
	}
	if got.PID != 0 {
		t.Fatalf("ProbeLockForTest pid = %d, want 0 (unknown)", got.PID)
	}
}

// TestProbeLockSkipsNonDirectoryProcEntry: a numeric-named regular file under
// procRoot is not a process, so it must be skipped and must not mark the
// lookup as having unreadable fd dirs.
func TestProbeLockSkipsNonDirectoryProcEntry(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 111, "0", path, "0100002")
	if err := os.WriteFile(filepath.Join(procRoot, "333"), []byte("not a proc dir"), 0o644); err != nil {
		t.Fatalf("write non-directory proc entry: %v", err)
	}
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if got.UnknownUID {
		t.Fatalf("non-directory proc entry forced unknown holder: %+v", got)
	}
	if got.PID != 111 {
		t.Fatalf("ProbeLockForTest pid = %d, want 111", got.PID)
	}
}

// TestProbeLockSkipsVanishedPidDir: a pid directory with no fd subdir (the
// process exited after /proc was listed) yields ENOENT, which is skipped
// rather than treated as an unreadable fd dir.
func TestProbeLockSkipsVanishedPidDir(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 111, "0", path, "0100002")
	if err := os.MkdirAll(filepath.Join(procRoot, "444"), 0o755); err != nil {
		t.Fatalf("mkdir vanished pid dir: %v", err)
	}
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if got.UnknownUID {
		t.Fatalf("vanished pid dir forced unknown holder: %+v", got)
	}
	if got.PID != 111 {
		t.Fatalf("ProbeLockForTest pid = %d, want 111", got.PID)
	}
}

// TestProbeLockClassifiesWrappedFlockErrors: a wrapped EWOULDBLOCK/EAGAIN is
// still classified as an exclusive holder.
func TestProbeLockClassifiesWrappedFlockErrors(t *testing.T) {
	path := heldLock(t)
	for _, err := range []error{
		fmt.Errorf("flock: %w", syscall.EWOULDBLOCK),
		fmt.Errorf("flock: %w", syscall.EAGAIN),
	} {
		got := statuscmd.ClassifyFlockErrorForTest(err, path)
		if got.State != "held" {
			t.Errorf("ClassifyFlockErrorForTest(%v) state = %q, want held", err, got.State)
		}
		if got.UnknownUID {
			t.Errorf("ClassifyFlockErrorForTest(%v) marked the known holder unknown", err)
		}
		if got.PID != os.Getpid() {
			t.Errorf("ClassifyFlockErrorForTest(%v) pid = %d, want %d", err, got.PID, os.Getpid())
		}
	}
}

// TestProbeLockMatchesDeletedFdTarget: a holder whose lock file was unlinked
// shows " (deleted)" in its /proc symlink; it still matches the lock path.
func TestProbeLockMatchesDeletedFdTarget(t *testing.T) {
	path := heldLock(t)
	procRoot := t.TempDir()
	fakeProcFd(t, procRoot, 7171, "3", path+" (deleted)", "0100002")
	t.Cleanup(statuscmd.SetTestProcRootForTest(procRoot))

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest state = %q, want held", got.State)
	}
	if got.UnknownUID {
		t.Fatalf("deleted-target holder was reported unknown: %+v", got)
	}
	if got.PID != 7171 {
		t.Fatalf("ProbeLockForTest pid = %d, want 7171", got.PID)
	}
}

// TestProbeLockDetectsAHeldLock: the probe must see an exclusive flock through
// a READ-ONLY descriptor, so a non-root status can ask the question on a lock
// file it may read but not write.
func TestProbeLockDetectsAHeldLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "held" {
		t.Fatalf("ProbeLockForTest on a held lock = %q, want held", got.State)
	}
	if got.UnknownUID {
		t.Fatalf("ProbeLockForTest reported the holder as unknown; this process owns the lock")
	}
	if got.PID != os.Getpid() {
		t.Fatalf("ProbeLockForTest holder pid = %d, want %d", got.PID, os.Getpid())
	}
}

// TestProbeLockFreeFileIsStale: a lock FILE nobody holds is stale, not absent
// (the pinned TestStatusReportsAStaleLockFile expects "stale" for this case).
func TestProbeLockFreeFileIsStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatalf("seed lock file: %v", err)
	}

	got := statuscmd.ProbeLockForTest(path)
	if got.State != "stale" {
		t.Fatalf("ProbeLockForTest on a free file = %q, want stale (no holder)", got.State)
	}
	if got.UnknownUID {
		t.Fatalf("ProbeLockForTest on a free file claimed an unknown holder")
	}
	if want := "stale (lock file present, no holder)"; got.Description != want {
		t.Errorf("describe() = %q, want %q", got.Description, want)
	}
}

// TestProbeLockMissingFileIsAbsent: no lock file at all is "not running".
func TestProbeLockMissingFileIsAbsent(t *testing.T) {
	got := statuscmd.ProbeLockForTest(filepath.Join(t.TempDir(), "absent.lock"))
	if got.State != "absent" {
		t.Fatalf("ProbeLockForTest on a missing file = %q, want absent", got.State)
	}
	if got.Description != "not running" {
		t.Errorf("describe() = %q, want %q", got.Description, "not running")
	}
}

// TestProbeLockClassifiesOpenErrors: ENOENT is absence; every other open error
// (EACCES, EPERM, anything else) is evidence of an unreadable holder, never
// "not running".
func TestProbeLockClassifiesOpenErrors(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		want    string
		unknown bool
	}{
		{
			name: "ENOENT",
			err:  &os.PathError{Op: "open", Path: "/x", Err: syscall.ENOENT},
			want: "absent",
		},
		{
			name:    "EACCES",
			err:     &os.PathError{Op: "open", Path: "/x", Err: syscall.EACCES},
			want:    "held",
			unknown: true,
		},
		{
			name:    "EPERM",
			err:     &os.PathError{Op: "open", Path: "/x", Err: syscall.EPERM},
			want:    "held",
			unknown: true,
		},
		{
			name:    "other",
			err:     errors.New("i/o error"),
			want:    "held",
			unknown: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := statuscmd.ClassifyLockOpenErrorForTest(tc.err)
			if got.State != tc.want {
				t.Errorf("state = %q, want %q", got.State, tc.want)
			}
			if got.UnknownUID != tc.unknown {
				t.Errorf("unknownUID = %v, want %v", got.UnknownUID, tc.unknown)
			}
		})
	}
}

// TestProbeLockClassifiesFlockErrors: EWOULDBLOCK/EAGAIN means an exclusive
// holder exists and is named when /proc allows; any other flock error is still
// held-unknown, never absent.
func TestProbeLockClassifiesFlockErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	held, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatalf("open lock: %v", err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatalf("take the lock: %v", err)
	}

	for _, err := range []error{syscall.EWOULDBLOCK, syscall.EAGAIN} {
		got := statuscmd.ClassifyFlockErrorForTest(err, path)
		if got.State != "held" {
			t.Errorf("ClassifyFlockErrorForTest(%v) state = %q, want held", err, got.State)
		}
		if got.UnknownUID {
			t.Errorf("ClassifyFlockErrorForTest(%v) marked the known holder unknown", err)
		}
		if got.PID != os.Getpid() {
			t.Errorf("ClassifyFlockErrorForTest(%v) pid = %d, want %d", err, got.PID, os.Getpid())
		}
	}

	got := statuscmd.ClassifyFlockErrorForTest(syscall.EINVAL, path)
	if got.State != "held" {
		t.Errorf("non-EWOULDBLOCK flock error state = %q, want held", got.State)
	}
	if !got.UnknownUID {
		t.Errorf("non-EWOULDBLOCK flock error did not mark the holder unknown")
	}
}

// TestProbeLockDescribeHeldUnknown pins the existing unknown-holder wording and
// the absent/stale wordings the pinned status tests rely on.
func TestProbeLockDescribeHeldUnknown(t *testing.T) {
	got := statuscmd.ClassifyLockOpenErrorForTest(&os.PathError{Op: "open", Path: "/x", Err: syscall.EACCES})
	if want := "held (holder's pid is not readable as this uid)"; got.Description != want {
		t.Errorf("held-unknown describe() = %q, want %q", got.Description, want)
	}
	absent := statuscmd.ProbeLockForTest(filepath.Join(t.TempDir(), "absent.lock"))
	if absent.Description != "not running" {
		t.Errorf("absent describe() = %q, want %q", absent.Description, "not running")
	}
	free := filepath.Join(t.TempDir(), "lock")
	if err := os.WriteFile(free, nil, 0o644); err != nil {
		t.Fatalf("seed lock file: %v", err)
	}
	stale := statuscmd.ProbeLockForTest(free)
	if stale.Description != "stale (lock file present, no holder)" {
		t.Errorf("stale describe() = %q", stale.Description)
	}
}
