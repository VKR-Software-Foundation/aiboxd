// Package firecracker implements ports.Runtime with the jailer + Firecracker
// invocation proven by demo/jailer-net/run.sh.
//
// Every constant and every argument order in this package is copied from that
// script, which produced a real boot (jailer confinement, 256 MiB guest,
// guest→host ICMP, TCP exec). Where a value is not obvious the line of the demo
// that fixes it is cited, because the whole point of this adapter is that it
// starts what the demo started and not what its author remembered.
//
// It runs no Firecracker API: the guest's only host surface is the vsock UDS
// under the jail, which is what --no-api exists for (run.sh:560-562).
package firecracker

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// ErrInvalidSpec is wrapped by every rejection of a BootSpec that would
// otherwise produce a VM the demo did not prove.
var ErrInvalidSpec = errors.New("firecracker: invalid boot spec")

// ErrInvalidRef is returned by Stop for a MachineRef that is not a pid.
var ErrInvalidRef = errors.New("firecracker: machine ref is not a pid")

// ErrPidFileMissing is returned when the jailer exits successfully but its pid
// file is absent, empty or not a pid.
//
// It is an error and not a zero ref on purpose: MachineRef 0 is indistinguishable
// from "no machine", and Stop would then be asked to signal pid 0, which is a
// process group.
var ErrPidFileMissing = errors.New("firecracker: jailer pid file missing or unreadable")

// Config is the adapter's configuration. It holds no package-level state, so a
// test can point it at a stub jailer in t.TempDir and the binary can point it at
// the real one without any process-global variable in between.
//
// JailerPath and ExecPath are the injection seam: they are the only two
// binaries this adapter ever execs, and neither is discovered by convention.
type Config struct {
	// JailerPath is the jailer binary (demo: jailer-v1.17.0-x86_64).
	JailerPath string
	// ExecPath is the Firecracker binary handed to --exec-file. Its BASENAME is
	// what the jailer names the pid file after (run.sh:598), so it is not
	// interchangeable with any other build name.
	ExecPath string
	// ChrootBase is --chroot-base-dir. The jailer nests its jail one level
	// deeper than this suggests: <ChrootBase>/<exec-basename>/<id>/root
	// (run.sh:45-51), which is why jailRoot below repeats that layout instead
	// of guessing a single level.
	ChrootBase string
	// RunUID and RunGID are the jailer's --uid/--gid. The TAP must be owned by
	// RunUID or the unprivileged VMM cannot attach to it (README constraint 3).
	RunUID uint32
	RunGID uint32
	// NetNSDir is the directory holding network-namespace handles. The jailer
	// is passed NetNSDir/<NetworkID>, because domain.Attachment.NetworkID is the
	// namespace identity and the jailer needs a path (/var/run/netns/<id>).
	NetNSDir string
	// ResourceLimit is the jailer's --resource-limit value. The demo pins
	// no-file=4096 (run.sh:575).
	ResourceLimit string
	// KernelArg, RootFSArg and WritableArg are the CHROOT-RELATIVE paths the
	// generated config names. The demo's are /vmlinux, /rootfs.erofs and
	// /artifact.ext4 (run.sh:403,409,415); they stay configurable only because
	// the config file's own name and the vsock path are also paths the jailer,
	// not this package, resolves.
	KernelArg   string
	RootFSArg   string
	WritableArg string

	// JailerEnv is an optional environment-completion hook with the same shape
	// as exec.Cmd.Env: each entry is "KEY=VALUE" appended to os.Environ().
	//
	// It exists because the only way to exercise the launch path without root
	// and without either real binary is to run a script in their place, and a
	// script needs values the adapter has no reason to pass. Production leaves
	// it nil.
	JailerEnv []string

	// Chown is the ownership seam for the staged jail. Nil means os.Chown.
	//
	// It exists for exactly the reason JailerEnv does: staging a writable drive
	// owned by RunUID requires CAP_CHOWN to a DIFFERENT uid, and the test
	// process has none. Without an injectable call the property that broke the
	// first real boot — the artifact must belong to the VMM's uid, or Firecracker
	// cannot open vdb for writing — could only be asserted by skipping the test.
	//
	// Do not delete it as "unnecessary indirection": with it, a test asserts the
	// exact path, uid and gid; without it, that assertion does not exist at all.
	Chown func(path string, uid, gid int) error
}

// defaults are the demo's values for every field whose demo value is a
// constant. New fills them in, so the production call site configures only the
// paths and ids its deployment chooses.
const (
	defaultResourceLimit = "no-file=4096"   // run.sh:575
	defaultKernelArg     = "/vmlinux"       // run.sh:403
	defaultRootFSArg     = "/rootfs.erofs"  // run.sh:409
	defaultWritableArg   = "/artifact.ext4" // run.sh:415
)

// jailerWaitBudget bounds how long Boot waits for the jailer to write its pid
// file. The jailer re-execs, so the witnessed process exits while the VMM keeps
// running; the pid file is what survives. The demo waited 10s for the socket
// (run.sh:584-587); the pid file appears before the socket, so the same budget
// is generous rather than tight.
const jailerWaitBudget = "10s"

// Runtime implements ports.Runtime by launching the proven jailer invocation.
//
// It holds only its Config and the state of the launches it has witnessed. The
// state exists because the jailer's exit status is the only way to report a
// failed boot promptly: Boot must not wait out its budget for a pid file that
// will never come. It is not a process table — nothing here matches on argv.
type Runtime struct {
	cfg Config

	mu      sync.Mutex
	pending map[string]*launchWatch
}

// launchWatch is one witnessed jailer launch.
//
// It is shared between the goroutine that owns the launch and the one waiting
// for its outcome, and its status fields have their OWN mutex (status,
// markExited): the reaper must not hold Runtime.mu while it blocks in Wait, and
// Boot's waiter reads the status through the watch even after the map entry was
// dropped. *exec.Cmd.ProcessState is written by Wait under this mutex so it is
// never read concurrently.
//
// The identity of an entry is checked by POINTER, never by name. A second Boot
// for the same sandbox id replaces the map entry, and the first launch's waiter
// must then leave the map alone: writing its own exit status into the second
// entry is how a relaunch gets poisoned.
type launchWatch struct {
	cmd    *exec.Cmd
	mux    sync.Mutex
	exited bool
	code   int
	// signal is closed once the exit status is recorded, so a cleanup that has
	// to wait for the reaper (the close-after-start failure) can do so without
	// polling.
	signal chan struct{}
}

// status reports the reaped exit status of this launch.
func (w *launchWatch) status() (exited bool, code int) {
	w.mux.Lock()
	defer w.mux.Unlock()
	return w.exited, w.code
}

// markExited records the exit status, and releases anything waiting on signal.
// The signal is closed outside the mutex; close(signal) is guarded by the
// exited flag being false beforehand, which the mutex makes atomic.
func (w *launchWatch) markExited(code int) {
	w.mux.Lock()
	first := !w.exited
	w.exited, w.code = true, code
	sig := w.signal
	w.mux.Unlock()
	if first && sig != nil {
		close(sig)
	}
}

// pid is the launch's own process id, or 0 when it was never started.
func (w *launchWatch) pid() int {
	if w == nil || w.cmd == nil || w.cmd.Process == nil {
		return 0
	}
	return w.cmd.Process.Pid
}

// New returns a Runtime for cfg. It does not touch the filesystem or the process
// table: an adapter that fails at construction because a directory is missing
// would make a configuration problem look like a boot problem.
func New(cfg Config) (*Runtime, error) {
	if cfg.JailerPath == "" {
		return nil, fmt.Errorf("%w: no jailer path", ErrInvalidSpec)
	}
	if cfg.ExecPath == "" {
		return nil, fmt.Errorf("%w: no exec file path", ErrInvalidSpec)
	}
	if cfg.ChrootBase == "" {
		return nil, fmt.Errorf("%w: no chroot base directory", ErrInvalidSpec)
	}
	if cfg.NetNSDir == "" {
		return nil, fmt.Errorf("%w: no netns directory", ErrInvalidSpec)
	}
	for _, p := range []string{cfg.ChrootBase, cfg.NetNSDir} {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%w: %q is not an absolute path", ErrInvalidSpec, p)
		}
		if clean := filepath.Clean(p); clean != p {
			return nil, fmt.Errorf("%w: %q is not a clean path (want %q)", ErrInvalidSpec, p, clean)
		}
	}
	if cfg.ResourceLimit == "" {
		cfg.ResourceLimit = defaultResourceLimit
	}
	if cfg.KernelArg == "" {
		cfg.KernelArg = defaultKernelArg
	}
	if cfg.RootFSArg == "" {
		cfg.RootFSArg = defaultRootFSArg
	}
	if cfg.WritableArg == "" {
		cfg.WritableArg = defaultWritableArg
	}
	if cfg.Chown == nil {
		cfg.Chown = os.Chown
	}
	return &Runtime{cfg: cfg, pending: map[string]*launchWatch{}}, nil
}

// execBase is the basename the jailer names everything after: the jail level
// and the pid file (run.sh:50,598).
func (r *Runtime) execBase() string { return filepath.Base(r.cfg.ExecPath) }

// sandboxDir is <chroot-base>/<exec-basename>/<id>, the jail parent the jailer
// creates and the level that holds the staged tree, the pid file and the
// xattrs the jailer sets (run.sh:45-51).
func (r *Runtime) sandboxDir(sandboxID string) string {
	return filepath.Join(r.cfg.ChrootBase, r.execBase(), sandboxID)
}

// jailRoot is the chroot root: everything Firecracker opens is relative to it
// (run.sh:23-29).
func (r *Runtime) jailRoot(sandboxID string) string {
	return filepath.Join(r.sandboxDir(sandboxID), "root")
}

// pidFilePath is <chroot-root>/<exec-file-basename>.pid (README constraint 1,
// run.sh:598).
func (r *Runtime) pidFilePath(sandboxID string) string {
	return filepath.Join(r.jailRoot(sandboxID), r.execBase()+".pid")
}

// vsockPath is the HOST-side socket. The config's uds_path is chroot-relative,
// so the dialable path is the jail root joined with it (run.sh:442-446).
func (r *Runtime) vsockPath(sandboxID string) string {
	return filepath.Join(r.jailRoot(sandboxID), strings.TrimPrefix(defaultVsockArg, "/"))
}

// defaultVsockArg is the demo's uds_path, /fc.sock (run.sh:433).
const defaultVsockArg = "/fc.sock"

// guestCID is the demo's guest_cid (run.sh:432). It is a constant because the
// demo proves CID 3 boots; a per-VM CID would be a new claim.
const guestCID = 3

// consoleArg is the chroot-relative serial_out_path (run.sh:436).
const consoleArg = "/serial.log"

// serialLogName is serial_out_path without its leading slash: the one console
// file that lives INSIDE the chroot, because the VMM resolves it there.
//
// stderrLogName is the jailer's own stderr, written by launch() OUTSIDE the
// chroot, beside root/ rather than inside it.
const (
	serialLogName = "serial.log"
	stderrLogName = "fc-stderr.log"
)

// consoleLogNames are the files the VMM writes, by their JAIL-RELATIVE names.
//
// The adapter owns these paths, and the two do NOT share a base:
//
//   - serialLogName is serial_out_path, resolved by the VMM INSIDE the chroot,
//     so it lives at <jail-root>/serial.log;
//   - stderrLogName is the jailer's own stderr, opened by launch() OUTSIDE the
//     chroot, so it lives at <sandbox-dir>/fc-stderr.log, beside root/.
//
// That is why a caller cannot pass a bare relative name and hope: no single
// relative name resolves to both, and none resolves to either from the daemon's
// CWD. BootSpec.ConsoleLogPaths therefore carries these jail-relative names and
// the adapter roots them (consoleLogPaths below) — the invariant that keeps the
// file the VMM writes equal to the file the console scanner reads.
//
// The stderr file is first by design: it is the one a failed boot is diagnosed
// from, so a sweep that stops at the first readable path sees the VMM's own
// error before the guest console.
var consoleLogNames = []string{stderrLogName, serialLogName}

// logTailLines bounds every quoted log in an error. A boot failure has to
// explain itself; it does not have to paste a megabyte into one line.
const logTailLines = 40

// consoleLogPaths resolves the jail-relative console names from spec to the host
// paths the VMM actually writes. It is the ONE place that maps a name to a base,
// so the scanner cannot be handed a base the writer did not use:
//
//   - serial.log is the chroot-relative serial_out_path, so its base is the jail
//     root;
//   - fc-stderr.log is launch()'s own redirect, so its base is the sandbox
//     directory (one level above root/).
//
// An empty spec.ConsoleLogPaths means "the adapter's own two", because the VMM
// writes both whether or not the caller named them.
func (r *Runtime) consoleLogPaths(sandboxID string, names []string) []string {
	if len(names) == 0 {
		names = consoleLogNames
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, filepath.Join(r.consoleLogBase(sandboxID, name), name))
	}
	return out
}

// consoleLogBase is the directory a jail-relative console name is rooted in.
func (r *Runtime) consoleLogBase(sandboxID, name string) string {
	if name == serialLogName {
		return r.jailRoot(sandboxID)
	}
	return r.sandboxDir(sandboxID)
}

// serialLogPath is the host path of serial_out_path: inside the chroot, because
// the VMM resolves the configured path there.
func (r *Runtime) serialLogPath(sandboxID string) string {
	return r.consoleLogBase(sandboxID, serialLogName) + string(os.PathSeparator) + serialLogName
}

// stderrLogPath is the file launch() redirects the jailer's stderr into. It is
// the base of every boot diagnosis, and it sits OUTSIDE the chroot so it is
// readable by the daemon for as long as the sandbox directory exists.
func (r *Runtime) stderrLogPath(sandboxID string) string {
	return r.consoleLogBase(sandboxID, stderrLogName) + string(os.PathSeparator) + stderrLogName
}

// validateConsoleLogName accepts only a bare, jail-relative file name.
//
// A caller may choose which files the console scanner looks at, but not where
// they are: the bases are the adapter's, because the adapter is what writes
// them (see consoleLogNames). An absolute path would name a file the VMM never
// writes, and a nested or parent-relative one would select a base the caller
// does not own.
func validateConsoleLogName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty console log name", ErrInvalidSpec)
	}
	if strings.ContainsRune(name, os.PathSeparator) || name == "." || name == ".." {
		return fmt.Errorf("%w: console log name %q is a path, not a file name: the "+
			"adapter chooses the base (%s is inside the jail root, %s beside it)",
			ErrInvalidSpec, name, serialLogName, stderrLogName)
	}
	return nil
}

// ifaceID is the demo's iface_id (run.sh:426).
const ifaceID = "eth0"

// parsePid turns a pid file's contents into a MachineRef. A pid that is not
// positive is not an identity, so it is rejected rather than returned.
func parsePid(b []byte) (domain.MachineRef, error) {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0, fmt.Errorf("%w: empty", ErrPidFileMissing)
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("%w: %q is not an integer", ErrPidFileMissing, s)
	}
	if n <= 0 {
		return 0, fmt.Errorf("%w: %d is not a positive pid", ErrPidFileMissing, n)
	}
	return domain.MachineRef(n), nil
}

// JailerExitError reports a jailer that exited before its pid file appeared. It
// carries the exit code and the tail of the jailer's stderr, which is where
// Firecracker's own startup failure lands: the jailer redirects nothing
// (run.sh:627-628).
//
// Diagnosis is the bounded tail of both files the VMM writes, each prefixed with
// its path, and it is what the Error() text carries. Stderr above is kept
// untruncated for a caller that wants all of it (and for the existing tests), but
// the error string is the part an operator reads, so it is the bounded form.
type JailerExitError struct {
	Code   int
	Stderr string
	// Diagnosis is the bounded stderr+serial tail, with file paths.
	Diagnosis string
}

func (e *JailerExitError) Error() string {
	if e.Diagnosis != "" {
		return fmt.Sprintf("firecracker: jailer exited with code %d before writing its pid file; what it wrote before exiting:\n%s",
			e.Code, e.Diagnosis)
	}
	if e.Stderr == "" {
		return fmt.Sprintf("firecracker: jailer exited with code %d before writing its pid file (it wrote nothing to its stderr log)", e.Code)
	}
	return fmt.Sprintf("firecracker: jailer exited with code %d before writing its pid file: %s", e.Code, e.Stderr)
}

// machine is the handle to one booted VM. It implements ports.Machine.
//
// jailDir is the adapter's own detail, not a port accessor: the directory is
// where this adapter staged the kernel and rootfs copies, so it is only
// meaningful to this adapter, and Stop reads it by asserting *machine. Adding it
// to ports.Machine instead would push a jailer layout convention into every
// other runtime, where it would be a field no implementation could honour.
type machine struct {
	ref          domain.MachineRef
	consolePaths []string
	vsock        string
	network      domain.Attachment
	// jailDir is <ChrootBase>/<exec-basename>/<id>: the tree to remove once the
	// process is gone. Empty means nothing was staged.
	jailDir string
}

func (m *machine) Ref() domain.MachineRef { return m.ref }

// ConsoleLogs returns the candidates in the order Boot received them, as a
// copy, so a readiness wait can be handed the list without a caller being able
// to rewrite what this machine reports.
func (m *machine) ConsoleLogs() []string {
	out := make([]string, len(m.consolePaths))
	copy(out, m.consolePaths)
	return out
}

func (m *machine) VsockPath() string { return m.vsock }

// GuestNetwork is the attachment the config was generated from, not a
// re-derivation, so the VMM config and the guest interface cannot drift.
func (m *machine) GuestNetwork() domain.Attachment { return m.network }

var _ ports.Machine = (*machine)(nil)
