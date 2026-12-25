package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/process"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The copy-back tests: the guest's writes live in the JAIL copy of the writable
// drive, because the VMM opens that copy read-write (stage.go's chown note), so
// Stop must move them back to the host artifact before it removes the tree.
//
// Every test here stages the two copies the boot would have: the host writable
// (what the artifact store handed the boot spec) and the jail copy under the
// jail root at the CHROOT-RELATIVE name from config.WritableArg.

// writableArg is the chroot-relative drive path the config defaults to, spelled
// as the literal the demo proves (/artifact.ext4) rather than read back from the
// adapter, so a silent rename of the constant fails here.
const writableArg = "/artifact.ext4"

// jailWritablePath is where the boot staged the writable inside the jail: the
// chroot-relative arg, rooted at <sandbox-dir>/root. It is the file Firecracker
// opens read-write, and therefore the file the guest writes land in.
func jailWritablePath(jailDir string) string {
	return filepath.Join(jailDir, "root", "artifact.ext4")
}

// stageWritable writes the HOST writable with hostContent and the JAIL copy with
// jailContent, the way a boot that ran a guest left them: the host file is the
// pre-boot copy, the jail file is the post-boot disk.
func stageWritable(t *testing.T, hostPath, jailDir, hostContent, jailContent string) {
	t.Helper()
	if err := os.WriteFile(hostPath, []byte(hostContent), 0o644); err != nil {
		t.Fatalf("write host writable %s: %v", hostPath, err)
	}
	jail := jailWritablePath(jailDir)
	if err := os.MkdirAll(filepath.Dir(jail), 0o755); err != nil {
		t.Fatalf("mkdir jail root %s: %v", filepath.Dir(jail), err)
	}
	if err := os.WriteFile(jail, []byte(jailContent), 0o644); err != nil {
		t.Fatalf("write jail writable %s: %v", jail, err)
	}
}

// stageWritableNoHost writes only the JAIL copy, for the cases where the host
// artifact is either absent or not supposed to be touched.
func stageWritableNoHost(t *testing.T, jailDir, jailContent string) {
	t.Helper()
	jail := jailWritablePath(jailDir)
	if err := os.MkdirAll(filepath.Dir(jail), 0o755); err != nil {
		t.Fatalf("mkdir jail root %s: %v", filepath.Dir(jail), err)
	}
	if err := os.WriteFile(jail, []byte(jailContent), 0o644); err != nil {
		t.Fatalf("write jail writable %s: %v", jail, err)
	}
}

// copybackMachine is the handle a boot with a writable drive returns: the jail
// directory it staged and the HOST writable the guest's writes belong in.
func copybackMachine(ref model.MachineRef, jailDir, hostWritable string) *boot.Machine {
	return boot.NewMachineWithWritable(ref, nil, "", model.Attachment{}, jailDir, hostWritable)
}

// readFileOrFail reads path, naming it on failure so a missing file says which.
func readFileOrFail(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// TestStopCopiesTheJailWritableBackBeforeRemovingTheTree is the defect this
// change exists to fix: the guest writes only ever landed in the jail copy, Stop
// removed the tree, and the host artifact kept its pre-boot content — so every
// clean stop lost every guest write, and Preserve then snapshotted the empty
// disk.
func TestStopCopiesTheJailWritableBackBeforeRemovingTheTree(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "A", "B")
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	_ = sleeper.Wait()
	if got := readFileOrFail(t, host); got != "B" {
		t.Fatalf("host writable = %q, want %q: the guest's writes were not copied back", got, "B")
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s still exists after Stop (stat err = %v)", jailDir, err)
	}
}

// TestStopCopiesBackForAVMThatAlreadyExited: ESRCH at the signal means gone, so
// the copy-back and the tree removal still run. A VM that exited on its own wrote
// to the jail copy exactly like one that was signalled, so skipping the copy-back
// there would lose the writes of every crash, every guest-initiated poweroff and
// every second Stop.
func TestStopCopiesBackForAVMThatAlreadyExited(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "pre-boot", "guest-writes-then-exit")
	// A pid that is certainly not running: above any configured pid_max.
	m := copybackMachine(model.MachineRef(1<<22), jailDir, host)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop of an already-exited VM = %v, want nil", err)
	}
	if got := readFileOrFail(t, host); got != "guest-writes-then-exit" {
		t.Fatalf("host writable = %q, want the jail copy's content: an exited VM's writes were discarded", got)
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s survived a stop of an already-exited VM", jailDir)
	}
}

// TestStopPreservesTheHostWritableModeAndOwner splits what the copy-back PROVES
// from what it only reasons about.
//
// PROVEN here, deterministically and unprivileged: the published host artifact
// keeps the mode it had, and it is owned by the daemon's own effective uid — a
// temp file created by this process and renamed over the artifact, not a copy
// that carried the jail copy's ownership.
//
// REASONED, not proven: the jail copy was chowned to RunUID so the VMM could open
// it read-write, and a plain copy and chown would carry that ownership to the host
// artifact. A test cannot make the jail copy owned by a DIFFERENT uid without
// CAP_CHOWN, and here RunUID is the test's own uid, so "the copy did not carry a
// foreign owner" is not measurable in this suite; what is measurable is that the
// owner is the daemon's, which is the value production (root) would publish.
func TestStopPreservesTheHostWritableModeAndOwner(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "A", "B")
	if err := os.Chmod(host, 0o640); err != nil {
		t.Fatal(err)
	}
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	_ = sleeper.Wait()
	info, err := os.Stat(host)
	if err != nil {
		t.Fatalf("stat host writable: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o640 {
		t.Fatalf("host writable mode = %o, want the 640 it had before the stop", got)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skipf("stat(2) ownership is not available from %T on this platform", info.Sys())
	}
	if got, want := st.Uid, uint32(os.Geteuid()); got != want {
		t.Fatalf("host writable owner = uid %d, want the daemon's uid %d: the published file was "+
			"not created by this process", got, want)
	}
	if got := readFileOrFail(t, host); got != "B" {
		t.Fatalf("host writable = %q, want %q", got, "B")
	}
}

// TestStopCopyBackReplacesTheHostFileNotADifferentOne pins that the copy lands on
// the host writable path itself, leaving no temp file behind and no stale copy
// beside it: the artifact store renames exactly this path to snapshot.ext4.
func TestStopCopyBackReplacesTheHostFileNotADifferentOne(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	hostDir := t.TempDir()
	host := filepath.Join(hostDir, "artifact.ext4")
	stageWritable(t, host, jailDir, "pre-boot", "post-boot-bytes")
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	_ = sleeper.Wait()
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		t.Fatalf("read host dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "artifact.ext4" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("host dir holds %v, want exactly [artifact.ext4]: a temp file survived the copy-back", names)
	}
}

// TestStopLeavesTheHostWritableAloneWhenTheKillFails: a kill that is refused
// means the VMM may still be writing the jail copy, so neither a half-written
// disk may be published nor the jail removed as evidence.
func TestStopLeavesTheHostWritableAloneWhenTheKillFails(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "host-pre-boot", "jail-with-guest-writes")
	if err := os.WriteFile(filepath.Join(jailDir, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(1, 0); !errors.Is(err, syscall.EPERM) {
		t.Skipf("pid 1 is signalable here (kill -0 = %v); cannot simulate a failing kill without root", err)
	}
	m := copybackMachine(model.MachineRef(1), jailDir, host)

	if err := rt.Stop(context.Background(), m); err == nil {
		t.Fatal("Stop = nil, want an error when the kill is refused")
	}
	if got := readFileOrFail(t, host); got != "host-pre-boot" {
		t.Fatalf("host writable = %q, want it untouched after a failed kill", got)
	}
	if _, err := os.Stat(jailWritablePath(jailDir)); err != nil {
		t.Fatalf("jail writable is gone after a failed kill: %v; the evidence is gone", err)
	}
}

// TestStopCreatesNoHostFileWithoutAWritablePath: a boot with no writable drive
// (WritablePath empty) has nothing to copy back, so Stop must not invent an
// empty artifact. The jail tree still goes: the copy-back is a no-op, not a
// reason to keep the ~196 MiB of staged images.
func TestStopCreatesNoHostFileWithoutAWritablePath(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	hostDir := t.TempDir()
	stageWritableNoHost(t, jailDir, "B")
	sleeper := startSleeper(t)
	// The handle a boot SPEC without a writable returns: no host writable.
	m := boot.NewMachine(model.MachineRef(sleeper.Process.Pid), nil, "", model.Attachment{}, jailDir)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop = %v, want nil when the boot had no writable drive", err)
	}
	_ = sleeper.Wait()
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		t.Fatalf("read host dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("Stop created %d entries in the host disk dir (%v), want none", len(entries), entries)
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s survived a Stop with no writable drive", jailDir)
	}
}

// TestStopDoesNotFailOrInventAFileWhenTheJailWritableIsMissing: the VMM may have
// consumed or the jailer may never have staged the drive; a missing jail copy is
// not a stop failure and must not truncate the host artifact to zero bytes.
func TestStopDoesNotFailOrInventAFileWhenTheJailWritableIsMissing(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	// The host file exists with content, the jail root exists, and only the
	// staged drive is absent.
	if err := os.WriteFile(host, []byte("host-pre-boot"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(jailDir, "root"), 0o755); err != nil {
		t.Fatal(err)
	}
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop = %v, want nil when the jail copy is missing", err)
	}
	_ = sleeper.Wait()
	info, err := os.Stat(host)
	if err != nil {
		t.Fatalf("host writable is gone after Stop: %v", err)
	}
	if info.Size() == 0 {
		t.Fatal("host writable was truncated to zero bytes by a stop with no jail copy")
	}
	if got := readFileOrFail(t, host); got != "host-pre-boot" {
		t.Fatalf("host writable = %q, want it untouched", got)
	}
}

// TestStopKeepsTheJailTreeWhenTheCopyBackFails: publishing a half-written disk is
// worse than a failed stop, and the tree is the only copy of the guest's writes —
// so the error is returned and the evidence stays.
func TestStopKeepsTheJailTreeWhenTheCopyBackFails(t *testing.T) {
	rt := failingCopybackRuntime(t)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "A", "B")
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	err := rt.Stop(context.Background(), m)
	_ = sleeper.Wait()
	if err == nil {
		t.Fatal("Stop = nil, want an error when the copy-back fails")
	}
	if got := readFileOrFail(t, host); got != "A" {
		t.Fatalf("host writable = %q, want the pre-boot content: a failed copy must not publish a disk", got)
	}
	if _, statErr := os.Stat(jailWritablePath(jailDir)); statErr != nil {
		t.Fatalf("jail writable is gone after a failed copy-back: %v; the only copy of the guest's writes is lost", statErr)
	}
}

// failingCopybackRuntime builds a controller whose copy-back seam fails at the
// step that publishes the disk, so the failure is the copy and nothing else. The
// injected step is the rename of the sync'd temp file onto the host artifact,
// which is the last thing that can fail before the tree would be removed.
func failingCopybackRuntime(t *testing.T) *process.Controller {
	t.Helper()
	cfg, err := config.New(config.Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
		// Only the publish step fails; the rest stay the os implementations,
		// which is what a partial seam struct is for.
		CopyBackOps: config.CopyBackOps{
			Rename: func(string, string) error { return errors.New("injected rename failure") },
		},
	})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	return process.New(cfg)
}

// TestStopCancelledDuringTheCopyPublishesNothing: Stop honours ctx in AwaitGone,
// and the copy-back must honour it too. A stop cancelled while the disk is being
// copied publishes nothing (the host artifact keeps its previous content), asks
// the seam for no rename at all, returns the context error, and keeps the jail —
// it still holds the only copy of the guest's writes.
//
// It is deterministic, not a race: the cancellation happens INSIDE the injected
// Copy step, which the copy-back reaches only after its own precondition, so the
// cancel is always set before the rename is decided. There is no sleep and no
// goroutine whose timing the assertion depends on.
func TestStopCancelledDuringTheCopyPublishesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	renamed := 0
	cfg, err := config.New(config.Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
		CopyBackOps: config.CopyBackOps{
			Copy: func(dst, src *os.File) (int64, error) {
				n, err := io.Copy(dst, src)
				cancel()
				return n, err
			},
			Rename: func(string, string) error {
				renamed++
				return nil
			},
		},
	})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	rt := process.New(cfg)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "A", "B")
	sleeper := startSleeper(t)
	m := copybackMachine(model.MachineRef(sleeper.Process.Pid), jailDir, host)

	err = rt.Stop(ctx, m)
	_ = sleeper.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop = %v, want the context error after a cancellation during the copy", err)
	}
	if got := readFileOrFail(t, host); got != "A" {
		t.Fatalf("host writable = %q, want the pre-boot content: a cancelled stop must not publish", got)
	}
	if renamed != 0 {
		t.Fatalf("the copy-back asked the seam for %d rename(s): a cancelled stop must not publish", renamed)
	}
	if _, statErr := os.Stat(jailWritablePath(jailDir)); statErr != nil {
		t.Fatalf("jail writable is gone after a cancelled stop: %v; the only copy of the guest's writes is lost", statErr)
	}
}

// TestStopCancelledBeforeTheCopyLeavesTheHostAlone: a context that is already
// cancelled must not even open the jail copy, so nothing is written and the jail
// stays for the next stop.
func TestStopCancelledBeforeTheCopyLeavesTheHostAlone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opened := 0
	cfg, err := config.New(config.Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
		CopyBackOps: config.CopyBackOps{
			Open: func(path string) (*os.File, error) {
				opened++
				return os.Open(path)
			},
		},
	})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	rt := process.New(cfg)
	jailDir := t.TempDir()
	host := filepath.Join(t.TempDir(), "artifact.ext4")
	stageWritable(t, host, jailDir, "A", "B")
	m := copybackMachine(model.MachineRef(1<<22), jailDir, host)

	if err := rt.Stop(ctx, m); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop = %v, want the context error", err)
	}
	if opened != 0 {
		t.Fatalf("the copy-back opened the jail copy %d time(s) with a cancelled context", opened)
	}
	if got := readFileOrFail(t, host); got != "A" {
		t.Fatalf("host writable = %q, want it untouched", got)
	}
	if _, statErr := os.Stat(jailWritablePath(jailDir)); statErr != nil {
		t.Fatalf("jail writable is gone after a cancelled stop: %v", statErr)
	}
}
