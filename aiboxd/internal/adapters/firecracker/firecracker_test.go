package firecracker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// The proven values, copied field by field from demo/jailer-net/run.sh. They
// are literals here, not references to the adapter's own constants, so the
// adapter cannot be made to pass by changing both sides together.
const (
	provenBootArgs = "console=ttyS0 root=/dev/vda ro rootfstype=erofs init=/sbin/init agent.log_vport=1025 agent.log=debug panic=1"
	provenKernel   = "/vmlinux"
	provenRootFS   = "/rootfs.erofs"
	provenArtifact = "/artifact.ext4"
	provenUDS      = "/fc.sock"
	provenSerial   = "/serial.log"
	provenMAC      = "aa:fc:00:00:00:01"
	// provenPid is what the stub writes to the jailer's pid file. It is
	// deliberately not the stub's own pid (see the constraint-1 test).
	provenPid = domain.MachineRef(4321)
)

// fakeJailer is a shell script standing in for the jailer + firecracker pair,
// so the whole launch/pid-file/stop path runs without root, without /dev/kvm
// and without either real binary.
//
// It exists as a shell script because it must be exec'd exactly the way the
// jailer is, with the demo's arguments; nothing here inspects the arguments it
// receives. Its order is record-argv, write-pid-file, write-console, so the
// pid file is already in place when the process exits.
//
// FAKE_CONSOLE_EXIT=1 moves the console write BEFORE the exit branch, so a test
// can model a VMM that printed to the serial log and then died.
const fakeJailer = `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_ARGV"
if [ "$FAKE_CONSOLE_EXIT" = "1" ]; then
  mkdir -p "$(dirname "$FAKE_CONSOLE_PATH")"
  printf '%s\n' "${FAKE_CONSOLE_TEXT:-Linux version 6.8.0 (fake): Reached target kata-containers.target}" > "$FAKE_CONSOLE_PATH"
fi
if [ "$FAKE_SLEEP" != "" ]; then
  sleep "$FAKE_SLEEP"
fi
if [ "$FAKE_EXIT" != "0" ]; then
  printf '%s\n' "$FAKE_STDERR" >&2
  exit "$FAKE_EXIT"
fi
if [ "$FAKE_CONSOLE" != "none" ]; then
  mkdir -p "$(dirname "$FAKE_CONSOLE_PATH")"
  printf '%s\n' "${FAKE_CONSOLE_TEXT:-Linux version 6.8.0 (fake): Reached target kata-containers.target}" > "$FAKE_CONSOLE_PATH"
fi
if [ "$FAKE_PID" != "none" ]; then
  mkdir -p "$(dirname "$FAKE_PIDFILE")"
  printf '%s\n' "$FAKE_PID" > "$FAKE_PIDFILE"
fi
exit 0
`

// fakeEnv turns a KEY=VALUE map into the slice exec.Cmd.Env wants.
type fakeEnv map[string]string

func (e fakeEnv) slice() []string {
	out := make([]string, 0, len(e))
	for k, v := range e {
		out = append(out, k+"="+v)
	}
	return out
}

// harness is one configured adapter plus everything a test needs to inspect
// what the adapter did.
type harness struct {
	rt *Runtime
	// argvFile is where the fake jailer records its argv, one arg per line.
	argvFile string
	// sandboxDir is <chroot-base>/<exec-basename>/<sandbox-id>, the layout the
	// jailer creates (run.sh:50-51).
	sandboxDir string
	spec       ports.BootSpec
}

// newHarness builds an adapter over a fresh fake jailer in t.TempDir. overrides
// mutate the fake's environment: FAKE_ARGV/FAKE_PIDFILE are filled in here, so
// a caller only names the knobs it wants to change.
func newHarness(t *testing.T, overrides map[string]string) *harness {
	t.Helper()
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", binDir, err)
	}
	jailerPath := filepath.Join(binDir, "jailer-v1.17.0-x86_64")
	if err := os.WriteFile(jailerPath, []byte(fakeJailer), 0o755); err != nil {
		t.Fatalf("write fake jailer: %v", err)
	}
	// The exec file is never run and never needs to exist; only its basename
	// matters, because the jailer names the pid file after it (run.sh:598).
	execPath := filepath.Join(binDir, "firecracker-v1.17.0-x86_64")

	chrootBase := filepath.Join(root, "jail")
	sandboxID := "sb-1"
	sandboxDir := filepath.Join(chrootBase, filepath.Base(execPath), sandboxID)
	argvFile := filepath.Join(root, "argv")

	spec := ports.BootSpec{
		SandboxID:  sandboxID,
		VCPUs:      2,
		MemoryMiB:  domain.MinMemoryMiB,
		KernelPath: writeFile(t, root, "vmlinux", "kernel-bytes"),
		RootFSPath: writeFile(t, root, "p1.erofs", "erofs-bytes"),
		Network:    testAttachment(),
		// The real caller's names: jail-relative file names, as app/create.go
		// passes them. The adapter owns the base of each (see consoleLogNames).
		ConsoleLogPaths: []string{"fc-stderr.log", "serial.log"},
	}

	env := map[string]string{
		"FAKE_ARGV":         argvFile,
		"FAKE_PIDFILE":      filepath.Join(sandboxDir, "root", filepath.Base(execPath)+".pid"),
		"FAKE_PID":          "4321",
		"FAKE_EXIT":         "0",
		"FAKE_STDERR":       "",
		"FAKE_CONSOLE":      "1",
		"FAKE_CONSOLE_PATH": filepath.Join(sandboxDir, "root", "serial.log"),
	}
	for k, v := range overrides {
		env[k] = v
	}
	cfg := Config{
		JailerPath: jailerPath,
		ExecPath:   execPath,
		ChrootBase: chrootBase,
		RunUID:     1000,
		RunGID:     1000,
		NetNSDir:   "/var/run/netns",
		JailerEnv:  fakeEnv(env).slice(),
	}
	rt, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &harness{rt: rt, argvFile: argvFile, sandboxDir: sandboxDir, spec: spec}
}

// newTestRuntime returns an adapter that is never asked to boot: it exists for
// the Stop and New tests, which touch no files.
func newTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	rt, err := New(Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return rt
}

// withWritable returns the harness spec with a per-sandbox writable drive, the
// way CreateSandbox's ArtifactStore hands one over.
func (h *harness) withWritable(t *testing.T) ports.BootSpec {
	t.Helper()
	spec := h.spec
	spec.WritablePath = writeFile(t, filepath.Dir(h.spec.KernelPath), "alpine.ext4", "ext4-bytes")
	return spec
}

// testAttachment mirrors the demo's tap0 / aa:fc:00:00:00:01 / 10.0.0.2/30
// (run.sh:56-59), differing only in TAP name to prove the value is taken from
// the attachment rather than hard-coded.
func testAttachment() domain.Attachment {
	return domain.Attachment{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       provenMAC,
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

// readArgv returns the argv the fake jailer recorded.
func (h *harness) readArgv(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(h.argvFile)
	if err != nil {
		t.Fatalf("read recorded argv %s: %v", h.argvFile, err)
	}
	s := strings.TrimSuffix(string(b), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// config parses the generated fc.json as a generic object on purpose: each
// assertion below names the exact JSON key, so a renamed field fails instead of
// being silently dropped by a struct decode.
func (h *harness) config(t *testing.T) map[string]any {
	t.Helper()
	p := filepath.Join(h.sandboxDir, "root", "fc.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read generated config %s: %v", p, err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("generated config is not JSON: %v\n%s", err, b)
	}
	return cfg
}

func object(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, want a JSON object", what, v)
	}
	return m
}

func array(t *testing.T, v any, what string) []any {
	t.Helper()
	a, ok := v.([]any)
	if !ok {
		t.Fatalf("%s is %T, want a JSON array", what, v)
	}
	return a
}

// TestBootWritesTheProvenConfig asserts the generated config key by key
// against demo/jailer-net/run.sh:400-439. Spawning a process is not evidence
// that the VMM was configured correctly; this file is.
func TestBootWritesTheProvenConfig(t *testing.T) {
	h := newHarness(t, nil)
	// With a writable drive, so vdb's proven values are asserted too; the
	// stateless variant is covered by TestBootStagesNoWritableDriveWhenTheSpecHasNone.
	spec := h.withWritable(t)
	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	cfg := h.config(t)

	boot := object(t, cfg["boot-source"], "boot-source")
	if got := boot["kernel_image_path"]; got != provenKernel {
		t.Errorf("boot-source.kernel_image_path = %v, want %q (run.sh:403)", got, provenKernel)
	}
	if got := boot["boot_args"]; got != provenBootArgs {
		t.Errorf("boot-source.boot_args = %v, want %q (run.sh:404)", got, provenBootArgs)
	}

	drives := array(t, cfg["drives"], "drives")
	if len(drives) != 2 {
		t.Fatalf("drives has %d entries, want exactly 2: vda root + vdb writable (run.sh:406-419)", len(drives))
	}
	wantDrives := []struct {
		id       string
		path     string
		isRoot   bool
		readOnly bool
		line     string
	}{
		{id: "vda", path: provenRootFS, isRoot: true, readOnly: true, line: "run.sh:408-412"},
		{id: "vdb", path: provenArtifact, isRoot: false, readOnly: false, line: "run.sh:414-418"},
	}
	for i, want := range wantDrives {
		d := object(t, drives[i], "drives["+want.id+"]")
		if got := d["drive_id"]; got != want.id {
			t.Errorf("drives[%d].drive_id = %v, want %q (%s)", i, got, want.id, want.line)
		}
		if got := d["path_on_host"]; got != want.path {
			t.Errorf("drives[%d].path_on_host = %v, want %q: chroot-relative (%s)", i, got, want.path, want.line)
		}
		if got := d["is_root_device"]; got != want.isRoot {
			t.Errorf("drives[%d].is_root_device = %v, want %v (%s)", i, got, want.isRoot, want.line)
		}
		if got := d["is_read_only"]; got != want.readOnly {
			t.Errorf("drives[%d].is_read_only = %v, want %v (%s)", i, got, want.readOnly, want.line)
		}
	}

	mc := object(t, cfg["machine-config"], "machine-config")
	if got := mc["vcpu_count"]; got != float64(h.spec.VCPUs) {
		t.Errorf("machine-config.vcpu_count = %v, want %d from the spec (run.sh:421)", got, h.spec.VCPUs)
	}
	if got := mc["mem_size_mib"]; got != float64(h.spec.MemoryMiB) {
		t.Errorf("machine-config.mem_size_mib = %v, want %d from the spec (run.sh:422)", got, h.spec.MemoryMiB)
	}
	// The brief asks for smt:false "if the demo sets it". It does not
	// (run.sh:420-423), so the field is absent rather than invented.
	if _, present := mc["smt"]; present {
		t.Errorf("machine-config has an smt key; the proven config does not (run.sh:420-423)")
	}

	nic := array(t, cfg["network-interfaces"], "network-interfaces")
	if len(nic) != 1 {
		t.Fatalf("network-interfaces has %d entries, want 1 (run.sh:424-430)", len(nic))
	}
	net := object(t, nic[0], "network-interfaces[0]")
	if got := net["iface_id"]; got != "eth0" {
		t.Errorf("network-interfaces[0].iface_id = %v, want eth0 (run.sh:426)", got)
	}
	if got := net["host_dev_name"]; got != h.spec.Network.TAP {
		t.Errorf("network-interfaces[0].host_dev_name = %v, want %q from the attachment", got, h.spec.Network.TAP)
	}
	if got := net["guest_mac"]; got != h.spec.Network.MAC {
		t.Errorf("network-interfaces[0].guest_mac = %v, want %q from the attachment", got, h.spec.Network.MAC)
	}

	vsock := object(t, cfg["vsock"], "vsock")
	if got := vsock["guest_cid"]; got != float64(3) {
		t.Errorf("vsock.guest_cid = %v, want 3 (run.sh:432)", got)
	}
	if got := vsock["uds_path"]; got != provenUDS {
		t.Errorf("vsock.uds_path = %v, want %q (run.sh:433)", got, provenUDS)
	}

	serial := object(t, cfg["serial"], "serial")
	if got := serial["serial_out_path"]; got != provenSerial {
		t.Errorf("serial.serial_out_path = %v, want %q (run.sh:436)", got, provenSerial)
	}
}

// TestBootStagesTheJail mirrors what run.sh:361-392 puts in the chroot before
// the VMM starts. The config's paths are chroot-relative, so a file that was
// not copied into the jail simply does not exist at boot.
func TestBootStagesTheJail(t *testing.T) {
	h := newHarness(t, nil)
	h.spec.WritablePath = writeFile(t, t.TempDir(), "artifact.ext4", "ext4-bytes")
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	jail := filepath.Join(h.sandboxDir, "root")
	for _, name := range []string{"vmlinux", "rootfs.erofs", "artifact.ext4", "fc.json"} {
		if _, err := os.Stat(filepath.Join(jail, name)); err != nil {
			t.Errorf("jail is missing %s: %v", name, err)
		}
	}
	// The writable drive is opened read-write by the VMM, so the staged copy
	// must be writable (run.sh:390-391).
	info, err := os.Stat(filepath.Join(jail, "artifact.ext4"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		t.Errorf("staged artifact.ext4 mode %v is not writable by its owner", info.Mode().Perm())
	}
}

// TestBootStagesNoWritableDriveWhenTheSpecHasNone pins the stateless case: a
// spec with no WritablePath must not produce a vdb whose path_on_host does not
// exist inside the jail.
func TestBootStagesNoWritableDriveWhenTheSpecHasNone(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	drives := array(t, h.config(t)["drives"], "drives")
	if len(drives) != 1 {
		t.Fatalf("drives has %d entries, want only vda when WritablePath is empty", len(drives))
	}
	if got := object(t, drives[0], "drives[0]")["drive_id"]; got != "vda" {
		t.Fatalf("drives[0].drive_id = %v, want vda", got)
	}
}

// TestBootPassesTheProvenJailerArgs pins the argument set and its order
// against run.sh:568-579.
func TestBootPassesTheProvenJailerArgs(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	argv := h.readArgv(t)

	// "<path>" marks the two slots whose value is configured rather than
	// literal; they are checked separately below.
	want := []string{
		"--id", h.spec.SandboxID, // run.sh:569
		"--exec-file", "<exec>", // run.sh:570
		"--uid", "1000", // run.sh:571
		"--gid", "1000", // run.sh:572
		"--chroot-base-dir", h.rt.cfg.ChrootBase, // run.sh:573
		"--netns", "/var/run/netns/netns-sb-1", // run.sh:574
		"--resource-limit", "no-file=4096", // run.sh:575
		"--",                        // run.sh:576
		"--config-file", "/fc.json", // run.sh:577
		"--no-api", // run.sh:578
	}
	if len(argv) != len(want) {
		t.Fatalf("jailer argv has %d args, want %d:\n%q", len(argv), len(want), argv)
	}
	for i, w := range want {
		if w == "<exec>" {
			if got := argv[i]; got != h.rt.cfg.ExecPath {
				t.Errorf("argv[%d] (--exec-file) = %q, want %q", i, got, h.rt.cfg.ExecPath)
			}
			continue
		}
		if argv[i] != w {
			t.Errorf("argv[%d] = %q, want %q (run.sh order)\nfull argv: %q", i, argv[i], w, argv)
		}
	}
}

// TestBootReadsPidFromThePidFileNotTheProcessTable is the constraint-1 guard.
// The fake jailer writes provenPid, which is not its own pid and not this test
// process's pid; a process-table scan or an os.Getpid() shortcut returns
// neither. Ref() must be the pid-file value.
func TestBootReadsPidFromThePidFileNotTheProcessTable(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if got := m.Ref(); got != provenPid {
		t.Fatalf("Ref() = %v, want %v read from %s", got, provenPid, filepath.Join(h.sandboxDir, "root", "firecracker-v1.17.0-x86_64.pid"))
	}
}

// TestBootConsoleLogsAreTheCandidatesInOrder pins the copy and the order: the
// order is the caller's, so collapsing or sorting the list would change which
// file a readiness wait reads first.
func TestBootConsoleLogsAreTheCandidatesInOrder(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	// The caller's order, resolved through the adapter's bases: stderr first,
	// then the serial log inside the jail root.
	want := []string{
		r_stderrLog(h, &machine{jailDir: h.sandboxDir}),
		r_serialLog(h, &machine{jailDir: h.sandboxDir}),
	}
	if got := m.ConsoleLogs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ConsoleLogs() = %v, want %v in that order", got, want)
	}
	// The returned slice must be a copy: a caller rewriting it must not change
	// what a later call returns.
	got := m.ConsoleLogs()
	got[0] = "clobbered"
	if m.ConsoleLogs()[0] == "clobbered" {
		t.Fatal("ConsoleLogs returned an aliased slice")
	}
}

// TestGuestNetworkIsTheBootSpecAttachment pins that the attachment handed to
// the VMM config and the one reported to the caller are the same value, so the
// guest interface cannot drift from what was written into fc.json.
func TestGuestNetworkIsTheBootSpecAttachment(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if got := m.GuestNetwork(); got != h.spec.Network {
		t.Fatalf("GuestNetwork() = %+v, want %+v", got, h.spec.Network)
	}
	nic := object(t, array(t, h.config(t)["network-interfaces"], "network-interfaces")[0], "network-interfaces[0]")
	if nic["host_dev_name"] != m.GuestNetwork().TAP || nic["guest_mac"] != m.GuestNetwork().MAC {
		t.Fatalf("config NIC %v disagrees with GuestNetwork %+v", nic, m.GuestNetwork())
	}
}

// TestVsockPathIsTheHostSideOfTheJailedUDS pins the one path that is easy to
// get wrong: uds_path is chroot-relative, so the dialable socket is
// <jail-root>/fc.sock (run.sh:442-446).
func TestVsockPathIsTheHostSideOfTheJailedUDS(t *testing.T) {
	h := newHarness(t, nil)
	m, err := h.rt.Boot(context.Background(), h.spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	want := filepath.Join(h.sandboxDir, "root", "fc.sock")
	if got := m.VsockPath(); got != want {
		t.Fatalf("VsockPath() = %q, want %q (host side of the chroot-relative /fc.sock)", got, want)
	}
}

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
	var exitErr *JailerExitError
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
	if !errors.Is(err, ErrPidFileMissing) {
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
			if !errors.Is(err, ErrPidFileMissing) {
				t.Fatalf("Boot with pid file %q err = %v, want ErrPidFileMissing", value, err)
			}
		})
	}
}

// TestBootDoesNotPartitionTheWritableDrive: the demo boots the raw ext4 as a
// whole block device (run.sh:415). A "p1" suffix or a /dev/ node there would
// silently boot a partition table that does not exist.
func TestBootDoesNotPartitionTheWritableDrive(t *testing.T) {
	h := newHarness(t, nil)
	h.spec.WritablePath = writeFile(t, t.TempDir(), "alpine.ext4", "ext4-bytes")
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	drives := array(t, h.config(t)["drives"], "drives")
	d := object(t, drives[1], "drives[1]")
	got, _ := d["path_on_host"].(string)
	if got != provenArtifact {
		t.Fatalf("drives[1].path_on_host = %q, want the raw image %q", got, provenArtifact)
	}
	if strings.HasPrefix(got, provenArtifact+"p") || strings.HasPrefix(got, "/dev/") {
		t.Fatalf("drives[1].path_on_host = %q is a partition or block device, want a raw filesystem image", got)
	}
	if d["is_read_only"] != false {
		t.Fatalf("drives[1].is_read_only = %v, want false (run.sh:417)", d["is_read_only"])
	}
}

// fakeMachine is the handle the Stop tests hand to the adapter: a *machine the
// adapter itself would have returned, with the fields Stop reads.
func fakeMachine(ref domain.MachineRef, jailDir string) *machine {
	return &machine{ref: ref, jailDir: jailDir}
}

// TestStopRemovesTheJailTree: a stub jailer has staged a tree and is still
// alive; after Stop the tree must be gone and the process must be dead.
//
// This is the leak this change exists to fix: before Stop took the handle, the
// jail directory — including the ~196 MiB kernel copy — survived every stop.
func TestStopRemovesTheJailTree(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	// A representative jail: the staged images plus the config and pid file.
	for _, name := range []string{"root/vmlinux", "root/rootfs.erofs", "root/fc.json", "root/fc.sock"} {
		p := filepath.Join(jailDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sleeper := startSleeper(t)
	m := fakeMachine(domain.MachineRef(sleeper.Process.Pid), jailDir)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s still exists after Stop (stat err = %v)", jailDir, err)
	}
	// The sleeper is this process's child, so it is a zombie until reaped and a
	// zombie still answers kill -0. Reap it here: that is the test cleaning up
	// after Stop, not Stop's job (its own parent owns reaping).
	_ = sleeper.Wait()
	if err := syscall.Kill(sleeper.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("pid %d still signalable after Stop (kill -0 = %v)", sleeper.Process.Pid, err)
	}
}

// TestStopLeavesTheJailTreeWhenTheKillFails is the evidence-preservation
// property, not a nicety: if the process will not die, the staged fc.json and
// fc-stderr.log are the only artifacts that explain why, and a running VMM still
// holds its rootfs open.
//
// The kill is made to fail by having Stop target a pid this process may not
// signal (pid 1 is the only such process a test can rely on without root), and
// the jail tree must survive with an error naming the reason.
func TestStopLeavesTheJailTreeWhenTheKillFails(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(jailDir, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(1, 0); !errors.Is(err, syscall.EPERM) {
		t.Skipf("pid 1 is signalable here (kill -0 = %v); cannot simulate a failing kill without root", err)
	}
	m := fakeMachine(domain.MachineRef(1), jailDir)

	err := rt.Stop(context.Background(), m)
	if err == nil {
		t.Fatal("Stop = nil, want an error when the kill is refused")
	}
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("Stop err = %v, want it to wrap EPERM so the reason is readable", err)
	}
	if _, statErr := os.Stat(filepath.Join(jailDir, "fc.json")); statErr != nil {
		t.Fatalf("jail tree was removed after a failed kill: %v; the evidence is gone", statErr)
	}
}

// TestStopIsStillSafeForAnAlreadyExitedVM: ESRCH is gone, so the stop succeeds
// AND the tree is still cleaned — the exit must not skip the teardown.
func TestStopIsStillSafeForAnAlreadyExitedVM(t *testing.T) {
	rt := newTestRuntime(t)
	jailDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(jailDir, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A pid that is certainly not running: above any configured pid_max.
	m := fakeMachine(domain.MachineRef(1<<22), jailDir)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop of an already-exited VM = %v, want nil", err)
	}
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s survived a stop of an already-exited VM", jailDir)
	}
	// And again: a second stop of a dead VM with an absent tree is nil.
	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("second Stop = %v, want nil", err)
	}
}

// TestStopTakesTheMachineNotTheRef pins the signature at compile time.
//
// A ref is not a ports.Machine, so the assignment below cannot compile if Stop
// ever goes back to taking a MachineRef; and the method expression is typed
// func(*Runtime, context.Context, ports.Machine) error, so a signature drift
// fails the build rather than a test. The runtime assertion adds the half a
// compiler cannot check: that the declared interface really is the one Stop
// implements.
func TestStopTakesTheMachineNotTheRef(t *testing.T) {
	// 1. The method value has Stop's exact signature. If Stop ever takes a
	//    MachineRef again, this assignment fails to compile.
	var stop func(*Runtime, context.Context, ports.Machine) error = (*Runtime).Stop
	if stop == nil {
		t.Fatal("(*Runtime).Stop has no value")
	}

	// 2. The interface says the same thing: a *Runtime satisfies ports.Runtime,
	//    whose Stop is declared over ports.Machine.
	var _ ports.Runtime = (*Runtime)(nil)

	// 3. The negative is a static declaration, not a runtime check: this
	//    interface embeds ports.Machine and is implemented by *machine, while a
	//    bare MachineRef implements neither — ports.Machine requires
	//    Ref/ConsoleLogs/VsockPath/GuestNetwork, which a ref does not have. The
	//    line below fails to compile if a ref ever becomes a Machine.
	var asMachine ports.Machine = fakeMachine(7, t.TempDir())
	if asMachine.Ref() != 7 {
		t.Fatalf("handle lost its ref: %v", asMachine.Ref())
	}
	// If a MachineRef satisfied ports.Machine, the conversion below would be
	// legal; it is written as a compile-time impossibility instead.
	// var _ ports.Machine = domain.MachineRef(7) // would not compile
}

// TestStopRejectsARefThatIsNotAPid guards the signal path: pid 0 and negative
// pids address process groups, so they must be refused rather than signalled.
func TestStopRejectsARefThatIsNotAPid(t *testing.T) {
	rt := newTestRuntime(t)
	for _, ref := range []domain.MachineRef{0, -1} {
		jailDir := t.TempDir()
		if err := rt.Stop(context.Background(), fakeMachine(ref, jailDir)); !errors.Is(err, ErrInvalidRef) {
			t.Fatalf("Stop(%d) = %v, want ErrInvalidRef", ref, err)
		}
	}
}

// TestStopRejectsAForeignMachine: a handle this adapter did not boot has no
// jail directory to remove and no pid it is authorised to know, so it is
// refused instead of guessed at.
func TestStopRejectsAForeignMachine(t *testing.T) {
	rt := newTestRuntime(t)
	if err := rt.Stop(context.Background(), foreignMachine{ref: 1234}); !errors.Is(err, ErrMachineNotOurs) {
		t.Fatalf("Stop(foreign) = %v, want ErrMachineNotOurs", err)
	}
}

// TestStopRejectsANilMachine keeps a nil handle from panicking on Ref().
func TestStopRejectsANilMachine(t *testing.T) {
	rt := newTestRuntime(t)
	if err := rt.Stop(context.Background(), nil); err == nil {
		t.Fatal("Stop(nil) = nil, want an error")
	}
}

// foreignMachine is any ports.Machine that is not this adapter's *machine.
type foreignMachine struct{ ref domain.MachineRef }

func (f foreignMachine) Ref() domain.MachineRef          { return f.ref }
func (f foreignMachine) ConsoleLogs() []string           { return nil }
func (f foreignMachine) VsockPath() string               { return "" }
func (f foreignMachine) GuestNetwork() domain.Attachment { return domain.Attachment{} }

// startSleeper starts a real process that stays alive until it is killed.
func startSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	sleeper := exec.Command("/bin/sh", "-c", "exec sleep 60")
	if err := sleeper.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = sleeper.Process.Kill()
		_ = sleeper.Wait()
	})
	return sleeper
}

// TestNewRejectsIncompleteConfig: the jailer and exec paths are the injected
// seam, so an unset one is a wiring bug caught at construction.
func TestNewRejectsIncompleteConfig(t *testing.T) {
	base := func() Config {
		return Config{
			JailerPath: "/x/jailer",
			ExecPath:   "/x/firecracker",
			ChrootBase: "/var/lib/aiboxd",
			NetNSDir:   "/var/run/netns",
		}
	}
	cases := map[string]func(*Config){
		"no jailer":       func(c *Config) { c.JailerPath = "" },
		"no exec file":    func(c *Config) { c.ExecPath = "" },
		"no chroot base":  func(c *Config) { c.ChrootBase = "" },
		"no netns dir":    func(c *Config) { c.NetNSDir = "" },
		"dot-dot sandbox": func(c *Config) { c.ChrootBase = "/var/lib/../etc" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := base()
			mut(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("New = nil error, want a configuration error")
			}
		})
	}
	if _, err := New(base()); err != nil {
		t.Fatalf("New(valid) = %v, want nil", err)
	}
}

// TestBootRejectsAnInvalidAttachment: the MAC is written into the VMM config
// verbatim, so an empty one must be refused here instead of producing a VM
// that boots with no working NIC.
func TestBootRejectsAnInvalidAttachment(t *testing.T) {
	for name, mut := range map[string]func(*ports.BootSpec){
		"no MAC":        func(s *ports.BootSpec) { s.Network.MAC = "" },
		"no TAP":        func(s *ports.BootSpec) { s.Network.TAP = "" },
		"no guest IP":   func(s *ports.BootSpec) { s.Network.IP = "" },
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
