package tests

import (
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/process"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// WHICH FILE THE COPY-BACK READS is the one thing copyback.go's own tests cannot
// prove: a wrong source is a MISSING source, and a missing source is documented
// success (TestStopDoesNotFailOrInventAFileWhenTheJailWritableIsMissing). So a
// jail-root level in copyback.go that drifted from the one staging and the jailer
// use would disable the copy-back silently, with every test still green.
//
// The closure test below closes it from the adapter's own end: it boots the real
// Boot over the fake jailer, has it STAGE a writable drive, and requires Stop to
// publish the file that `cfg.JailRoot(sandboxID)` + WritableArg names. The jail
// root is derived from config, never rebuilt here, so a layout change that
// copyback.go does not follow leaves the host artifact untouched and fails.
//
// The canary assertion inside it keeps the literal the demo proves
// (/artifact.ext4 under <sandbox-dir>/root), so neither side can be "fixed" by
// editing both.

// TestStopCopiesBackTheFileTheAdaptersOwnLayoutNames is the closure test.
func TestStopCopiesBackTheFileTheAdaptersOwnLayoutNames(t *testing.T) {
	h := newHarness(t, nil)
	spec := h.withWritable(t)
	// The HOST drive lives outside the jail; Boot copies it in and returns it on
	// the handle, so Stop has a destination.
	hostDrive := spec.WritablePath
	staged, err := h.rt.Boot(context.Background(), spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	m, ok := staged.(*boot.Machine)
	if !ok {
		t.Fatalf("Boot returned %T, want *boot.Machine", staged)
	}

	// The canary, spelled out: the jailer chroots into <sandbox-dir>/root, and the
	// drive the VMM opens read-write is the chroot-relative /artifact.ext4 there.
	sandboxID := filepath.Base(h.sandboxDir)
	jailCopy := filepath.Join(h.sandboxDir, "root", "artifact.ext4")
	// The adapter must resolve the drive to that same file, or the staging Boot
	// just did wrote a path this test does not look at.
	if got := filepath.Join(h.rt.Config().JailRoot(sandboxID), "artifact.ext4"); got != jailCopy {
		t.Fatalf("the adapter resolves the staged drive to %q, but the jailer chroots into %q",
			got, jailCopy)
	}
	// What the guest wrote: the jail copy, not the host artifact.
	if err := os.WriteFile(jailCopy, []byte("guest-writes"), 0o644); err != nil {
		t.Fatalf("write the staged jail copy %s: %v", jailCopy, err)
	}

	if err := process.New(h.rt.Config()).Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := readFileOrFail(t, hostDrive); got != "guest-writes" {
		t.Fatalf("host writable = %q, want %q: Stop read a path other than the one the adapter's "+
			"jail layout names for the staged drive", got, "guest-writes")
	}
	if _, err := os.Stat(jailCopy); !os.IsNotExist(err) {
		t.Fatalf("jail copy %s survived Stop: %v", jailCopy, err)
	}
}

// TestStagedWritableDriveIsWhereTheLayoutSaysItIs pins the other half: the file
// staging wrote is the file `cfg.JailRoot` names. Together with the test above,
// a jail-root rename on either side fails a test instead of no-op'ing the
// copy-back.
func TestStagedWritableDriveIsWhereTheLayoutSaysItIs(t *testing.T) {
	h := newHarness(t, nil)
	spec := h.withWritable(t)
	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	staged := filepath.Join(h.rt.Config().JailRoot(filepath.Base(h.sandboxDir)), "artifact.ext4")
	if got := readFileOrFail(t, staged); got != "ext4-bytes" {
		t.Fatalf("staged drive at %q = %q, want the boot spec's writable bytes", staged, got)
	}
	if got := readFileOrFail(t, spec.WritablePath); got != "ext4-bytes" {
		t.Fatalf("host drive = %q, want it left as staging found it before any stop", got)
	}
}

// TestCopybackMachineWithNoLayoutIsStillAStop keeps the seam honest: whatever
// config the copy-back uses to find the jail root, a handle with no writable
// drive (or no jail directory) still stops without inventing a file.
func TestCopybackMachineWithNoLayoutIsStillAStop(t *testing.T) {
	cfg := stopOnlyConfig(t)
	jailDir := t.TempDir()
	m := boot.NewMachineWithWritable(1<<22, nil, "", model.Attachment{}, jailDir, filepath.Join(t.TempDir(), "artifact.ext4"))
	if err := process.New(cfg).Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop with no staged drive = %v, want nil", err)
	}
	if _, err := os.Stat(m.HostWritable()); !os.IsNotExist(err) {
		t.Fatalf("Stop created %s for a jail with no writable drive: %v", m.HostWritable(), err)
	}
}

// stopOnlyConfig is a validated config for a controller that is never asked to
// boot.
func stopOnlyConfig(t *testing.T) config.Config {
	t.Helper()
	cfg, err := config.New(config.Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
	})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	return cfg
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
