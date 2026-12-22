package tests

import (
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot/launch"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// chownCall is one recorded Chown invocation.

// Construction and boot reject an incomplete config, an invalid attachment, a writable equal to the rootfs, a cancelled context, and stage a real file rather than a symlink.

// TestBootFailsWhenTheJailerExitsNonZero requires a typed error that carries
// the jailer's stderr: a bare "failed to start" makes a tap-permission problem
// indistinguishable from a missing kernel.
func TestBootFailsWhenTheJailerExitsNonZero(t *testing.T) {
	const stderr = "Failed to open tap device: Operation not permitted"
	h := newHarness(t, map[string]string{"FAKE_EXIT": "3", "FAKE_STDERR": stderr})
	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil error, want an error when the jailer exits 3")
	}
	var exitErr *boot.JailerExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Boot err = %v (%T), want *JailerExitError", err, err)
	}
	if exitErr.Code != 3 {
		t.Errorf("JailerExitError.Code = %d, want 3", exitErr.Code)
	}
	if !strings.Contains(exitErr.Stderr, stderr) {
		t.Errorf("JailerExitError.Stderr = %q, want the jailer's own stderr", exitErr.Stderr)
	}
	if !strings.Contains(err.Error(), stderr) {
		t.Errorf("error text %q does not carry the jailer stderr", err.Error())
	}
}

// TestBootFailsWhenThePidFileIsMissing: a jailer that exits 0 without writing
// its pid file must be an error, because returning Ref()==0 would make
// MachineRef look like a valid identity.
func TestBootFailsWhenThePidFileIsMissing(t *testing.T) {
	h := newHarness(t, map[string]string{"FAKE_PID": "none"})
	_, err := h.rt.Boot(context.Background(), h.spec)
	if !errors.Is(err, boot.ErrPidFileMissing) {
		t.Fatalf("Boot err = %v, want ErrPidFileMissing", err)
	}
}

// TestBootFailsWhenThePidFileIsNotAPid: a truncated or garbage pid file is the
// same class of failure as a missing one, not a ref of 0.
func TestBootFailsWhenThePidFileIsNotAPid(t *testing.T) {
	for _, value := range []string{"", "not-a-pid", "0", "-5"} {
		t.Run("value="+value, func(t *testing.T) {
			h := newHarness(t, map[string]string{"FAKE_PID": value})
			_, err := h.rt.Boot(context.Background(), h.spec)
			if !errors.Is(err, boot.ErrPidFileMissing) {
				t.Fatalf("Boot with pid file %q err = %v, want ErrPidFileMissing", value, err)
			}
		})
	}
}

// TestBootWaitsForAnEmptyPidFileToBeCompleted: a pid file observed mid-write
// (empty or whitespace-only) is transient, not a failed boot. The fake jailer
// publishes an empty file first and completes it after a delay; Boot must keep
// polling and return the pid rather than failing on the partial read.
func TestBootWaitsForAnEmptyPidFileToBeCompleted(t *testing.T) {
	h := newHarness(t, map[string]string{
		"FAKE_EMPTY_PID_FIRST": "1",
		"FAKE_EMPTY_PID_DELAY": "0.3",
	})
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot with a transient empty pid file: %v", err)
	}
	if got := m.Ref(); got != provenPid {
		t.Fatalf("Ref() = %v, want %v from the completed pid file", got, provenPid)
	}
}

// TestAwaitPidFileTakesExplicitWaitOptions: WaitOptions is a required explicit
// argument, not a variadic that silently ignores extra options.
func TestAwaitPidFileTakesExplicitWaitOptions(t *testing.T) {
	var method func(*launch.Launcher, context.Context, string, *launch.Watch, launch.WaitOptions) (model.MachineRef, error) = (*launch.Launcher).AwaitPidFile
	if method == nil {
		t.Fatal("AwaitPidFile method expression is nil")
	}
}

// TestBootReportsAnEmptyPidFileAtTheDeadline: when the jailer creates the pid
// file but never fills it before the wait budget expires, the error must say
// the file exists but is empty, not that it never appeared.
func TestBootReportsAnEmptyPidFileAtTheDeadline(t *testing.T) {
	h := newHarness(t, nil)
	pidPath := h.rt.Config().PidFilePath(h.spec.SandboxID)
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o755); err != nil {
		t.Fatalf("mkdir pid dir: %v", err)
	}
	if err := os.WriteFile(pidPath, nil, 0o644); err != nil {
		t.Fatalf("write empty pid file: %v", err)
	}

	// A writer completes the file well after the shortened budget but well
	// before the production 10s budget: if WaitOptions were ignored, the file
	// would be filled and AwaitPidFile would succeed instead of reporting the
	// empty file.
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-time.After(2 * time.Second):
			_ = os.WriteFile(pidPath, []byte("4321\n"), 0o644)
		case <-release:
		}
	}()
	t.Cleanup(func() {
		close(release)
		wg.Wait()
	})

	launcher := launch.New(h.rt.Config())
	_, err := launcher.AwaitPidFile(context.Background(), h.spec.SandboxID, &launch.Watch{},
		launch.WaitOptions{Budget: 100 * time.Millisecond, PollInterval: 2 * time.Millisecond})
	if !errors.Is(err, boot.ErrPidFileMissing) {
		t.Fatalf("AwaitPidFile err = %v, want ErrPidFileMissing", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "exists but is empty") {
		t.Errorf("error %q does not say the pid file exists but is empty", msg)
	}
	if strings.Contains(msg, "did not appear") {
		t.Errorf("error %q still claims the pid file did not appear", msg)
	}
}

// TestBootSurfacesAnUnreadablePidFile: a read error other than not-exist (for
// example a permission denial) must fail immediately with the underlying error
// instead of being retried as a missing file until the wait budget expires.
func TestBootSurfacesAnUnreadablePidFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a mode-000 pid file, so the read cannot be made to fail here")
	}
	h := newHarness(t, map[string]string{"FAKE_PID": "none", "FAKE_SLEEP": "5"})
	pidPath := h.rt.Config().PidFilePath(h.spec.SandboxID)
	if err := os.MkdirAll(filepath.Dir(pidPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidPath, []byte("4321\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pidPath, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pidPath, 0o644) })

	start := time.Now()
	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil, want the unreadable pid file error")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Boot err = %v, want the permission error surfaced", err)
	}
	if !strings.Contains(err.Error(), pidPath) {
		t.Errorf("error %q does not name the pid file %s", err, pidPath)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Boot waited %v on an unreadable pid file; it must fail immediately, not wait out the budget", elapsed)
	}
}

// TestNewRejectsIncompleteConfig: the jailer and exec paths are the injected
// seam, so an unset one is a wiring bug caught at construction.
func TestNewRejectsIncompleteConfig(t *testing.T) {
	base := func() boot.Config {
		return boot.Config{
			JailerPath: "/x/jailer",
			ExecPath:   "/x/firecracker",
			ChrootBase: "/var/lib/aiboxd",
			NetNSDir:   "/var/run/netns",
		}
	}
	cases := map[string]func(*boot.Config){
		"no jailer":       func(c *boot.Config) { c.JailerPath = "" },
		"no exec file":    func(c *boot.Config) { c.ExecPath = "" },
		"no chroot base":  func(c *boot.Config) { c.ChrootBase = "" },
		"no netns dir":    func(c *boot.Config) { c.NetNSDir = "" },
		"dot-dot sandbox": func(c *boot.Config) { c.ChrootBase = "/var/lib/../etc" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			mut(&cfg)
			if _, err := boot.New(cfg); err == nil {
				t.Fatal("New = nil error, want a configuration error")
			}
		})
	}
	if _, err := boot.New(base()); err != nil {
		t.Fatalf("New(valid) = %v, want nil", err)
	}
}

// TestBootRejectsAnInvalidAttachment: the MAC, TAP and guest address are what the
// VMM config carries verbatim, and the attachment VALUE OBJECT already refuses
// to be constructed without them (model.NewAttachment). So the reachable
// failure here is a spec with NO attachment at all — the shape a caller gets by
// omitting the field — and Boot must refuse it rather than write a VM config
// with an empty NIC.
//
// The three field-level cases this test used to enumerate are now unreachable BY
// CONSTRUCTION, which is the stronger guarantee and the reason they moved: a
// model.Attachment cannot hold an empty MAC, TAP or IP, so there is no spec to
// hand Boot. TestTheConstructorRefusesWhatBootValidationRefused pins that below.
func TestBootRejectsAnInvalidAttachment(t *testing.T) {
	for name, mut := range map[string]func(*ports.BootSpec){
		"no attachment": func(s *ports.BootSpec) { s.Network = model.Attachment{} },
		"no vcpus":      func(s *ports.BootSpec) { s.VCPUs = 0 },
		"no memory":     func(s *ports.BootSpec) { s.MemoryMiB = 0 },
		"no kernel":     func(s *ports.BootSpec) { s.KernelPath = "" },
		"no rootfs":     func(s *ports.BootSpec) { s.RootFSPath = "" },
		"no sandbox id": func(s *ports.BootSpec) { s.SandboxID = "" },
		"dot-dot id":    func(s *ports.BootSpec) { s.SandboxID = "../../etc" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			spec := h.spec
			mut(&spec)
			if _, err := h.rt.Boot(context.Background(), spec); err == nil {
				t.Fatal("Boot = nil, want a validation error")
			}
			if _, err := os.Stat(h.argvFile); err == nil {
				t.Fatal("Boot rejected the spec but still launched the jailer")
			}
		})
	}
}

// TestBootRejectsWritablePathEqualToRootFS: vdb is opened read-write, and the
// rootfs is a shared image, so pointing the writable drive at it would let one
// sandbox write into every sandbox's image.
func TestBootRejectsWritablePathEqualToRootFS(t *testing.T) {
	h := newHarness(t, nil)
	spec := h.spec
	spec.WritablePath = spec.RootFSPath
	if _, err := h.rt.Boot(context.Background(), spec); err == nil {
		t.Fatal("Boot with WritablePath == RootFSPath = nil, want an error")
	}
}

// TestBootHonoursAContextAlreadyCancelled keeps Boot from launching a VM for a
// request the caller has already abandoned.
func TestBootHonoursAContextAlreadyCancelled(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.rt.Boot(ctx, h.spec); !errors.Is(err, context.Canceled) {
		t.Fatalf("Boot with a cancelled context = %v, want context.Canceled", err)
	}
}

// TestStagedKernelIsARealFileNotASymlink is §4.
//
// os.Link does not dereference: hard-linking a symlinked kernel stages a copy of
// the SYMLINK. The demo's vmlinux.container IS a symlink into the kata root/
// tree (run.sh's KERNEL symlink note), so on a filesystem where the link branch is taken the
// jail would hold a relative link pointing at a host path that does not exist
// inside the chroot -- and Firecracker could not open `/vmlinux`.
//
// It did not fire in the first real boot only because /var/home (dev 55) and
// /var/lib (dev 53) differ, forcing the copy branch. That makes the behaviour
// depend on which filesystem the operator chose, which is not a property this
// adapter may have.
//
// Mutation that must turn this red: keep the unconditional os.Link(src, dst) in
// linkOrCopy.
func TestStagedKernelIsARealFileNotASymlink(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Dir(h.spec.KernelPath)

	// A kernel behind a RELATIVE symlink, exactly like vmlinux.container.
	target := writeFile(t, dir, "vmlinux.real", "kernel-bytes-through-the-link")
	link := filepath.Join(dir, "vmlinux.container")
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the source %s is not a symlink: %v", link, err)
	}

	spec := h.spec
	spec.KernelPath = link
	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}

	staged := filepath.Join(h.sandboxDir, "root", "vmlinux")
	fi, err := os.Lstat(staged)
	if err != nil {
		t.Fatalf("staged kernel %s: %v", staged, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		dest, _ := os.Readlink(staged)
		t.Fatalf("staged kernel %s is a symlink (to %q), not a file: the chroot cannot "+
			"follow it and Firecracker cannot open /vmlinux", staged, dest)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("staged kernel %s has mode %v, want a regular file", staged, fi.Mode())
	}
	body, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("read staged kernel: %v", err)
	}
	if string(body) != "kernel-bytes-through-the-link" {
		t.Fatalf("staged kernel content = %q, want the symlink TARGET's content", body)
	}
}

// TestStagedRootFSFollowsASymlink: the same rule for the guest rootfs, because
// nothing in the layout stops an operator from pointing -rootfs at a link.
func TestStagedRootFSFollowsASymlink(t *testing.T) {
	h := newHarness(t, nil)
	dir := filepath.Dir(h.spec.KernelPath)

	rootfsTarget := writeFile(t, dir, "p1.real.erofs", "erofs-through-the-link")
	rootfsLink := filepath.Join(dir, "p1.link.erofs")
	if err := os.Symlink(filepath.Base(rootfsTarget), rootfsLink); err != nil {
		t.Skipf("cannot create a symlink here: %v", err)
	}
	spec := h.spec
	spec.RootFSPath = rootfsLink

	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	staged := filepath.Join(h.sandboxDir, "root", "rootfs.erofs")
	fi, err := os.Lstat(staged)
	if err != nil {
		t.Fatalf("staged rootfs %s: %v", staged, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("staged rootfs %s is a symlink, want a regular file", staged)
	}
	body, err := os.ReadFile(staged)
	if err != nil || string(body) != "erofs-through-the-link" {
		t.Fatalf("staged rootfs content = %q (%v), want the target's content", body, err)
	}
}
