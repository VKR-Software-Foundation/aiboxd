package tests

import (
	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/jail"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The shared adapter harness: a shell stub standing in for the jailer + firecracker pair, a staged jail with the demo's proven literals, and the JSON/argv readers.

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
	provenPid = model.MachineRef(4321)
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
// The pid file is written atomically (temp in the same directory, then mv), so
// a reader never observes a truncated file. FAKE_EMPTY_PID_FIRST=1 deliberately
// publishes an empty pid file first, for FAKE_EMPTY_PID_DELAY seconds (default
// 0.3), before the completed one, so a test can model a transient empty read
// deterministically.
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
  if [ "$FAKE_EMPTY_PID_FIRST" = "1" ]; then
    : > "$FAKE_PIDFILE"
    sleep "${FAKE_EMPTY_PID_DELAY:-0.3}"
  fi
  tmp="$FAKE_PIDFILE.tmp.$$"
  printf '%s\n' "$FAKE_PID" > "$tmp"
  mv "$tmp" "$FAKE_PIDFILE"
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

// harness is one configured booter plus everything a test needs to inspect
// what the adapter did.
type harness struct {
	rt *boot.Booter
	// argvFile is where the fake jailer records its argv, one arg per line.
	argvFile string
	// sandboxDir is <chroot-base>/<exec-basename>/<sandbox-id>, the layout the
	// jailer creates (run.sh's JAIL_PARENT/JAIL_ROOT layout).
	sandboxDir string
	// procRoot is the fixture /proc tree the injected confinement checker reads.
	procRoot string
	// env is the fake jailer's environment, retained so a test can change one
	// knob without restating all of them.
	env  map[string]string
	spec ports.BootSpec
}

// newHarness builds a booter over a fresh fake jailer in t.TempDir. overrides
// mutate the fake's environment: FAKE_ARGV/FAKE_PIDFILE are filled in here, so
// a caller only names the knobs it wants to change.
func newHarness(t *testing.T, overrides map[string]string) *harness {
	t.Helper()
	return newHarnessWithConfig(t, overrides, nil)
}

// newHarnessWithConfig is newHarness with a hook to mutate the config before
// validation, for the cgroup enable/disable and cleanup-root tests.
func newHarnessWithConfig(t *testing.T, overrides map[string]string, mutate func(*config.Config)) *harness {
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
	// matters, because the jailer names the pid file after it (run.sh sets
	// PIDFILE to <jail-root>/<exec-basename>.pid).
	execPath := filepath.Join(binDir, "firecracker-v1.17.0-x86_64")

	chrootBase := filepath.Join(root, "jail")
	sandboxID := "sb-1"
	sandboxDir := filepath.Join(chrootBase, filepath.Base(execPath), sandboxID)
	argvFile := filepath.Join(root, "argv")
	procRoot := filepath.Join(root, "proc")

	spec := ports.BootSpec{
		SandboxID:  sandboxID,
		VCPUs:      2,
		MemoryMiB:  model.MinMemoryMiB,
		KernelPath: writeFile(t, root, "vmlinux", "kernel-bytes"),
		RootFSPath: writeFile(t, root, "p1.erofs", "erofs-bytes"),
		Network:    testAttachment(),
		// The real caller's names: jail-relative file names, as the composition
		// root passes them. The adapter owns the base of each (see consoleLogNames).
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
	raw := config.Config{
		JailerPath: jailerPath,
		ExecPath:   execPath,
		ChrootBase: chrootBase,
		RunUID:     1000,
		RunGID:     1000,
		NetNSDir:   "/var/run/netns",
		JailerEnv:  fakeEnv(env).slice(),
	}
	// Keep failed-boot cgroup cleanup inside the test's temp tree instead of
	// the host's default hierarchy.
	raw.Cgroup.Root = t.TempDir()
	if mutate != nil {
		mutate(&raw)
	}
	cfg, err := config.New(raw)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h := &harness{
		rt:         mustBooter(t, cfg),
		argvFile:   argvFile,
		sandboxDir: sandboxDir,
		procRoot:   procRoot,
		env:        env,
		spec:       spec,
	}
	// A fake proc view for the pid the stub writes, so Boot's confinement check
	// runs the real CheckConfinement against a confined process without a real
	// chroot or VMM. Tests that want a mismatch mutate this fixture.
	h.installProc(t, int(provenPid), cfg.RunUID, cfg.RunGID)
	checker := jail.New(cfg.RunUID, cfg.RunGID)
	checker.ProcRoot = procRoot
	h.rt.SetConfinementCheck(checker.CheckConfinement)
	return h
}

// setEnv changes the fake jailer's environment for the next Boot, keeping every
// knob the harness already set.
func (h *harness) setEnv(t *testing.T, overrides map[string]string) {
	t.Helper()
	for k, v := range overrides {
		h.env[k] = v
	}
	h.rt.SetJailerEnv(fakeEnv(h.env).slice())
}

// installProc lays out a fixture /proc/<pid> entry that the confinement check
// sees as a confined VMM: status with the given uid/gid, root/fc.json, and a
// mount namespace distinct from the fixture's self namespace.
func (h *harness) installProc(t *testing.T, pid int, uid, gid uint32) {
	t.Helper()
	procDir := filepath.Join(h.procRoot, strconv.Itoa(pid))
	root := filepath.Join(procDir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir proc root fixture: %v", err)
	}
	status := fmt.Sprintf("Name:\tvmm\nUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\n",
		uid, uid, uid, uid, gid, gid, gid, gid)
	if err := os.WriteFile(filepath.Join(procDir, "status"), []byte(status), 0o644); err != nil {
		t.Fatalf("write proc status fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write proc fc.json fixture: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(procDir, "ns"), 0o755); err != nil {
		t.Fatalf("mkdir proc ns fixture: %v", err)
	}
	link := filepath.Join(procDir, "ns", "mnt")
	_ = os.Remove(link)
	if err := os.Symlink("mnt:[4026532000]", link); err != nil {
		t.Fatalf("symlink proc ns/mnt fixture: %v", err)
	}
	selfNS := filepath.Join(h.procRoot, "self", "ns")
	if err := os.MkdirAll(selfNS, 0o755); err != nil {
		t.Fatalf("mkdir self ns fixture: %v", err)
	}
	selfLink := filepath.Join(selfNS, "mnt")
	if _, err := os.Lstat(selfLink); os.IsNotExist(err) {
		if err := os.Symlink("mnt:[4026531840]", selfLink); err != nil {
			t.Fatalf("symlink self ns/mnt fixture: %v", err)
		}
	}
}

// mustBooter builds the booter under test, failing the test rather than the
// harness if the config were rejected.
func mustBooter(t *testing.T, cfg config.Config) *boot.Booter {
	t.Helper()
	b, err := boot.New(cfg)
	if err != nil {
		t.Fatalf("boot.New: %v", err)
	}
	return b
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
// (run.sh's TAP=tap0, GUEST_MAC and GUEST_IP defaults), differing only in TAP
// name to prove the value is taken from the attachment rather than hard-coded.
func testAttachment() model.Attachment {
	att, err := model.NewAttachment(model.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       provenMAC,
	})
	if err != nil {
		panic("testAttachment: " + err.Error())
	}
	return att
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
