package tests

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/backend/sweep"
	"aiboxd/internal/adapters/inbound/cli/options"
)

// fakeProcSpec describes one fake /proc/<pid> entry. Zero values default to an
// aiboxd comm, an O_RDWR fd/0 pointing at target, and a normal fdinfo file.
type fakeProcSpec struct {
	cgroup string
	target string
	comm   string
	flags  string
	omitFD bool
}

// fakeProcEntry writes one fake /proc/<pid> entry under procRoot: a cgroup
// file carrying the given content, a comm file naming aiboxd, and a writable
// fd/0 symlink pointing at target with a matching fdinfo/0.
func fakeProcEntry(t *testing.T, procRoot string, pid int, cgroup, target string) {
	t.Helper()
	fakeProcEntryWith(t, procRoot, pid, fakeProcSpec{cgroup: cgroup, target: target})
}

// fakeProcEntryWith writes a fake /proc/<pid> entry with explicit comm, fdinfo
// flags, or no fd directory at all.
func fakeProcEntryWith(t *testing.T, procRoot string, pid int, spec fakeProcSpec) {
	t.Helper()
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir fake proc entry: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte(spec.cgroup), 0o644); err != nil {
		t.Fatalf("write fake cgroup: %v", err)
	}
	comm := spec.comm
	if comm == "" {
		comm = "aiboxd"
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatalf("write fake comm: %v", err)
	}
	if spec.omitFD {
		return
	}
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatalf("mkdir fake fd dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "fdinfo"), 0o755); err != nil {
		t.Fatalf("mkdir fake fdinfo dir: %v", err)
	}
	if err := os.Symlink(spec.target, filepath.Join(dir, "fd", "0")); err != nil {
		t.Fatalf("symlink fake fd: %v", err)
	}
	flags := spec.flags
	if flags == "" {
		flags = "0100002"
	}
	if err := os.WriteFile(filepath.Join(dir, "fdinfo", "0"), []byte("pos:\t0\nflags:\t"+flags+"\n"), 0o644); err != nil {
		t.Fatalf("write fake fdinfo: %v", err)
	}
}

// holdLock takes the lock through sweep.LockFile and releases it on cleanup.
func holdLock(t *testing.T, lockPath string) {
	t.Helper()
	f, err := sweep.LockFile(lockPath)
	if err != nil {
		t.Fatalf("pre-take the lock: %v", err)
	}
	t.Cleanup(func() { f.Close() })
}

// TestLockHeldBySystemdServiceNamesTheUnit: when the holder's cgroup is the
// default aiboxd.service, the refusal tells the operator to use systemctl
// instead of the raw sentinel message.
func TestLockHeldBySystemdServiceNamesTheUnit(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntry(t, procRoot, 4242, "0::/system.slice/aiboxd.service\n", lockPath)
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"systemd service",
		"pid 4242",
		"systemctl status aiboxd",
		"systemctl restart aiboxd",
		lockPath,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "another aiboxd holds the chroot base lock") {
		t.Errorf("message %q still carries the raw sentinel text", msg)
	}
}

// TestLockHeldByCustomSystemdUnitNamesThatUnit: a non-default .service unit is
// named verbatim in the refusal.
func TestLockHeldByCustomSystemdUnitNamesThatUnit(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntry(t, procRoot, 4343, "0::/system.slice/aiboxd-prod.service\n", lockPath)
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"aiboxd-prod.service",
		"pid 4343",
		"systemctl status aiboxd-prod",
		"systemctl restart aiboxd-prod",
		lockPath,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "another aiboxd holds the chroot base lock") {
		t.Errorf("message %q still carries the raw sentinel text", msg)
	}
}

// TestLockHeldByNonSystemdHolderKeepsRawMessage: a .scope holder is not a
// systemd service, so the raw sentinel message stays.
func TestLockHeldByNonSystemdHolderKeepsRawMessage(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntry(t, procRoot, 4444, "0::/system.slice/other.scope\n", lockPath)
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "another aiboxd holds the chroot base lock") {
		t.Errorf("message %q does not carry the raw sentinel text", msg)
	}
	if strings.Contains(msg, "systemd") {
		t.Errorf("message %q claims a systemd unit for a .scope holder", msg)
	}
	if !strings.Contains(msg, lockPath) {
		t.Errorf("message %q does not name the lock path %q", msg, lockPath)
	}
}

// TestLockHeldWithNoMatchingHolderKeepsRawMessage: an empty fake proc root
// means no holder could be identified, so the raw sentinel message stays.
func TestLockHeldWithNoMatchingHolderKeepsRawMessage(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntry(t, procRoot, 4545, "0::/system.slice/aiboxd.service\n", filepath.Join(t.TempDir(), "unrelated"))
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "another aiboxd holds the chroot base lock") {
		t.Errorf("message %q does not carry the raw sentinel text", msg)
	}
	if strings.Contains(msg, "systemd") {
		t.Errorf("message %q claims a systemd unit with no matching holder", msg)
	}
}

// TestSetTestProcRootRestoresThePreviousRoot: the restore func returned by
// SetTestProcRoot puts the previous root back.
func TestSetTestProcRootRestoresThePreviousRoot(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	rootA := t.TempDir()
	fakeProcEntry(t, rootA, 4646, "0::/system.slice/aiboxd-alpha.service\n", lockPath)
	rootB := t.TempDir()
	fakeProcEntry(t, rootB, 4747, "0::/system.slice/aiboxd-beta.service\n", lockPath)

	restoreA := sweep.SetTestProcRoot(rootA)
	t.Cleanup(restoreA)
	restoreB := sweep.SetTestProcRoot(rootB)
	restoreB() // must put rootA back

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	if !strings.Contains(err.Error(), "aiboxd-alpha.service") {
		t.Errorf("message %q does not name the restored root's unit aiboxd-alpha.service", err.Error())
	}

	restoreA()
	// Back on the real /proc: the refusal still wraps the sentinel.
	if _, err := sweep.LockFile(lockPath); !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("after restore, LockFile error = %v, want ErrLockHeld", err)
	}
}

// TestLockHeldByNestedUserSystemdServiceNamesLeafUnit: a user unit cgroup has
// intermediate .service segments (user@1000.service). The leaf aiboxd.service
// is the unit, and the guidance must use systemctl --user.
func TestLockHeldByNestedUserSystemdServiceNamesLeafUnit(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntry(t, procRoot, 4848,
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/aiboxd.service\n",
		lockPath)
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"aiboxd.service",
		"pid 4848",
		"systemctl --user status aiboxd.service",
		"systemctl --user restart aiboxd.service",
		lockPath,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "user@1000.service") {
		t.Errorf("message %q names the intermediate user manager unit user@1000.service", msg)
	}
}

// TestLockHeldByReadOnlyOpenerKeepsRawMessage: a process that merely opened
// the lock read-only is not the flock holder and must not be blamed.
func TestLockHeldByReadOnlyOpenerKeepsRawMessage(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 4949, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		target: lockPath,
		flags:  "0100000",
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "another aiboxd holds the chroot base lock") {
		t.Errorf("message %q does not carry the raw sentinel text", msg)
	}
	if strings.Contains(msg, "systemd") {
		t.Errorf("message %q blames a systemd unit for a read-only opener", msg)
	}
}

// TestLockHeldByMultipleWritableOpenersIsAmbiguous: two writable openers in
// systemd services that both look like aiboxd cannot identify one holder, so
// the refusal falls back to the raw sentinel.
func TestLockHeldByMultipleWritableOpenersIsAmbiguous(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntry(t, procRoot, 5001, "0::/system.slice/aiboxd.service\n", lockPath)
	fakeProcEntry(t, procRoot, 5002, "0::/system.slice/aiboxd-other.service\n", lockPath)
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "another aiboxd holds the chroot base lock") {
		t.Errorf("message %q does not carry the raw sentinel text", msg)
	}
	if strings.Contains(msg, "systemd") {
		t.Errorf("message %q blames a unit when writable openers are ambiguous", msg)
	}
}

// TestLockHeldByMultipleWritableOpenersPrefersUniqueAiboxd: among multiple
// writable openers, the unique one whose comm is aiboxd is the holder.
func TestLockHeldByMultipleWritableOpenersPrefersUniqueAiboxd(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	holdLock(t, lockPath)

	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5101, fakeProcSpec{
		cgroup: "0::/system.slice/unrelated.service\n",
		target: lockPath,
		comm:   "other",
	})
	fakeProcEntry(t, procRoot, 5102, "0::/system.slice/aiboxd-prod.service\n", lockPath)
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("a second LockFile succeeded while the lock was held")
	}
	if !errors.Is(err, sweep.ErrLockHeld) {
		t.Fatalf("error %v does not wrap ErrLockHeld", err)
	}
	msg := err.Error()
	for _, want := range []string{
		"aiboxd-prod.service",
		"pid 5102",
		"systemctl status aiboxd-prod",
		"systemctl restart aiboxd-prod",
		lockPath,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "unrelated.service") {
		t.Errorf("message %q blamed the non-aiboxd opener unrelated.service", msg)
	}
}

// TestSystemdServiceProcessFindsAiboxdService: the permission-error scan needs
// only comm and cgroup (no fd directory) and ignores processes whose comm is
// not aiboxd.
func TestSystemdServiceProcessFindsAiboxdService(t *testing.T) {
	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5201, fakeProcSpec{
		cgroup: "0::/system.slice/other.service\n",
		comm:   "other",
		omitFD: true,
	})
	fakeProcEntryWith(t, procRoot, 5202, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		omitFD: true,
	})
	if _, err := os.Stat(filepath.Join(procRoot, "5202", "fd")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fake entry unexpectedly has an fd dir: %v", err)
	}
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	pid, unit, user, ok := sweep.SystemdServiceProcessForTest()
	if !ok {
		t.Fatal("systemdServiceProcess found no aiboxd service process")
	}
	if pid != 5202 {
		t.Errorf("pid = %d, want 5202", pid)
	}
	if unit != "aiboxd.service" {
		t.Errorf("unit = %q, want aiboxd.service", unit)
	}
	if user {
		t.Error("system unit was reported as a user unit")
	}
}

// TestSystemdServiceProcessReportsUserSliceUnit: the permission-error scan also
// recognises user-slice cgroups and returns the leaf unit.
func TestSystemdServiceProcessReportsUserSliceUnit(t *testing.T) {
	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5250, fakeProcSpec{
		cgroup: "0::/user.slice/user-1000.slice/user@1000.service/app.slice/aiboxd.service\n",
		omitFD: true,
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	pid, unit, user, ok := sweep.SystemdServiceProcessForTest()
	if !ok {
		t.Fatal("systemdServiceProcess found no aiboxd user service process")
	}
	if pid != 5250 {
		t.Errorf("pid = %d, want 5250", pid)
	}
	if unit != "aiboxd.service" {
		t.Errorf("unit = %q, want aiboxd.service", unit)
	}
	if !user {
		t.Error("user-slice unit was reported as a system unit")
	}
}

// TestSystemdServiceProcessSameUnitMultipleCandidates: multiple aiboxd
// processes in the same unit still identify that unit (using the first pid).
func TestSystemdServiceProcessSameUnitMultipleCandidates(t *testing.T) {
	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5301, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		omitFD: true,
	})
	fakeProcEntryWith(t, procRoot, 5302, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		omitFD: true,
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	pid, unit, _, ok := sweep.SystemdServiceProcessForTest()
	if !ok {
		t.Fatal("systemdServiceProcess found no aiboxd service process")
	}
	if pid != 5301 {
		t.Errorf("pid = %d, want first pid 5301", pid)
	}
	if unit != "aiboxd.service" {
		t.Errorf("unit = %q, want aiboxd.service", unit)
	}
}

// TestSystemdServiceProcessDifferentUnitsIsAmbiguous: multiple aiboxd
// processes in different units cannot identify one holder, so the scan fails.
func TestSystemdServiceProcessDifferentUnitsIsAmbiguous(t *testing.T) {
	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5401, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd-a.service\n",
		omitFD: true,
	})
	fakeProcEntryWith(t, procRoot, 5402, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd-b.service\n",
		omitFD: true,
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	if _, _, _, ok := sweep.SystemdServiceProcessForTest(); ok {
		t.Fatal("systemdServiceProcess identified a holder when two units matched")
	}
}

// TestSystemdServiceProcessMixedSystemAndUserSameUnitIsAmbiguous: a system and
// a user unit can share the same unit name (aiboxd.service). The guidance
// differs (systemctl vs systemctl --user), so the scan must report ambiguity.
func TestSystemdServiceProcessMixedSystemAndUserSameUnitIsAmbiguous(t *testing.T) {
	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5501, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		omitFD: true,
	})
	fakeProcEntryWith(t, procRoot, 5502, fakeProcSpec{
		cgroup: "0::/user.slice/user-1000.slice/user@1000.service/app.slice/aiboxd.service\n",
		omitFD: true,
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	if _, _, _, ok := sweep.SystemdServiceProcessForTest(); ok {
		t.Fatal("systemdServiceProcess identified a holder when system and user units shared a name")
	}
}

// TestLockFilePermissionErrorWithSystemdCandidatePreservesPermission: a chmod
// 000 lock file with an aiboxd systemd process returns systemd guidance but
// preserves the original permission error and does not claim ErrLockHeld.
func TestLockFilePermissionErrorWithSystemdCandidatePreservesPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 is bypassed by root")
	}
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatalf("create lock file: %v", err)
	}
	if err := os.Chmod(lockPath, 0); err != nil {
		t.Fatalf("chmod lock file: %v", err)
	}
	t.Cleanup(func() { os.Chmod(lockPath, 0o644) })

	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5601, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		omitFD: true,
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("LockFile succeeded on an unreadable lock file")
	}
	msg := err.Error()
	for _, want := range []string{
		"systemd service",
		"systemctl status aiboxd",
		"systemctl restart aiboxd",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q does not contain %q", msg, want)
		}
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("error %v does not wrap os.ErrPermission", err)
	}
	if errors.Is(err, sweep.ErrLockHeld) {
		t.Errorf("error %v must not wrap ErrLockHeld on the permission path", err)
	}
}

// TestLockFilePermissionErrorWithNoSystemdCandidateReturnsRawError: without a
// systemd aiboxd candidate, the permission error is returned as-is.
func TestLockFilePermissionErrorWithNoSystemdCandidateReturnsRawError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 000 is bypassed by root")
	}
	lockPath := filepath.Join(t.TempDir(), options.LockFileName)
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatalf("create lock file: %v", err)
	}
	if err := os.Chmod(lockPath, 0); err != nil {
		t.Fatalf("chmod lock file: %v", err)
	}
	t.Cleanup(func() { os.Chmod(lockPath, 0o644) })

	procRoot := t.TempDir()
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("LockFile succeeded on an unreadable lock file")
	}
	msg := err.Error()
	if strings.Contains(msg, "systemctl") {
		t.Errorf("message %q contains systemctl guidance without a candidate", msg)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("error %v does not wrap os.ErrPermission", err)
	}
	if errors.Is(err, sweep.ErrLockHeld) {
		t.Errorf("error %v must not wrap ErrLockHeld on the permission path", err)
	}
}

// TestLockFileNonexistentPathDoesNotUseSystemdFallback: an open permission
// error for a lock path that does not exist as a regular file must not blame a
// systemd service, even when one is present in the fake proc tree.
func TestLockFileNonexistentPathDoesNotUseSystemdFallback(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod 0555 is bypassed by root")
	}
	parent := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatalf("chmod parent: %v", err)
	}
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	lockPath := filepath.Join(parent, options.LockFileName)

	procRoot := t.TempDir()
	fakeProcEntryWith(t, procRoot, 5701, fakeProcSpec{
		cgroup: "0::/system.slice/aiboxd.service\n",
		omitFD: true,
	})
	t.Cleanup(sweep.SetTestProcRoot(procRoot))

	_, err := sweep.LockFile(lockPath)
	if err == nil {
		t.Fatal("LockFile succeeded in a read-only directory")
	}
	msg := err.Error()
	if strings.Contains(msg, "systemctl") {
		t.Errorf("message %q contains systemctl guidance for a nonexistent lock path", msg)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("error %v does not wrap os.ErrPermission", err)
	}
	if errors.Is(err, sweep.ErrLockHeld) {
		t.Errorf("error %v must not wrap ErrLockHeld for a nonexistent lock path", err)
	}
}
