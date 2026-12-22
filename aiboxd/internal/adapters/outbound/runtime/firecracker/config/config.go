// Package config is the firecracker adapter's configuration: what the composition
// root gives the runtime, and what the runtime refuses before it creates
// anything.
//
// It is the leaf of the slice. It holds the Config, its construction-time
// validation, the boot-spec validation every launch runs first, the jail layout
// the other components share, and the sentinels they all wrap. Nothing here
// launches a process, reads /proc, or knows what a jail directory looks like on
// disk: those are boot, sweep, process and jail.
package config

import (
	"aiboxd/internal/domain/sandbox/model"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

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
	// what the jailer names the pid file after (run.sh's `PIDFILE`), so it is not
	// interchangeable with any other build name.
	ExecPath string
	// ChrootBase is --chroot-base-dir. The jailer nests its jail one level
	// deeper than this suggests: <ChrootBase>/<exec-basename>/<id>/root
	// (run.sh's `JAIL_PARENT`/`JAIL_ROOT` layout), which is why jailRoot below repeats that layout instead
	// of guessing a single level.
	ChrootBase string
	// RunUID and RunGID are the jailer's --uid/--gid. The TAP must be owned by
	// RunUID or the unprivileged VMM cannot attach to it (README constraint 3).
	RunUID uint32
	RunGID uint32
	// NetNSDir is the directory holding network-namespace handles. The jailer
	// is passed NetNSDir/<NetworkID>, because sandbox.Attachment.NetworkID is the
	// namespace identity and the jailer needs a path (/var/run/netns/<id>).
	NetNSDir string
	// ResourceLimit is the jailer's --resource-limit value. The demo pins
	// no-file=4096 (run.sh's `--resource-limit`).
	ResourceLimit string
	// KernelArg, RootFSArg and WritableArg are the CHROOT-RELATIVE paths the
	// generated config names. The demo's are /vmlinux, /rootfs.erofs and
	// /artifact.ext4 (run.sh's fc.json image paths); they stay configurable only because
	// the config file's own name and the vsock path are also paths the jailer,
	// not this package, resolves.
	KernelArg   string
	RootFSArg   string
	WritableArg string

	// Cgroup configures the per-VM cgroup the jailer creates. New fills in
	// defaults; Disabled opts out.
	Cgroup CgroupConfig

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
	defaultResourceLimit = "no-file=4096"   // run.sh --resource-limit
	defaultKernelArg     = "/vmlinux"       // run.sh fc.json kernel_image_path
	defaultRootFSArg     = "/rootfs.erofs"  // run.sh fc.json vda path
	defaultWritableArg   = "/artifact.ext4" // run.sh fc.json vdb path
)

// New validates cfg and fills in the demo's defaults for every field the caller
// left empty. It does not touch the filesystem or the process table: an adapter
// that fails at construction because a directory is missing would make a
// configuration problem look like a boot problem.
//
// It returns the config, not an adapter: the adapter is the root package's Runtime,
// which composes the components that take this value.
func New(cfg Config) (Config, error) {
	if cfg.JailerPath == "" {
		return Config{}, fmt.Errorf("%w: no jailer path", ErrInvalidSpec)
	}
	if cfg.ExecPath == "" {
		return Config{}, fmt.Errorf("%w: no exec file path", ErrInvalidSpec)
	}
	if cfg.ChrootBase == "" {
		return Config{}, fmt.Errorf("%w: no chroot base directory", ErrInvalidSpec)
	}
	if cfg.NetNSDir == "" {
		return Config{}, fmt.Errorf("%w: no netns directory", ErrInvalidSpec)
	}
	for _, p := range []string{cfg.ChrootBase, cfg.NetNSDir} {
		if !filepath.IsAbs(p) {
			return Config{}, fmt.Errorf("%w: %q is not an absolute path", ErrInvalidSpec, p)
		}
		if clean := filepath.Clean(p); clean != p {
			return Config{}, fmt.Errorf("%w: %q is not a clean path (want %q)", ErrInvalidSpec, p, clean)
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
	if err := normalizeCgroup(&cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ExecBase is the basename the jailer names everything after: the jail level
// and the pid file (run.sh's `JAIL_PARENT` and `PIDFILE`).
func (c Config) ExecBase() string { return filepath.Base(c.ExecPath) }

// SandboxDir is <chroot-base>/<exec-basename>/<id>, the jail parent the jailer
// creates and the level that holds the staged tree, the pid file and the
// xattrs the jailer sets (run.sh's `JAIL_PARENT`/`JAIL_ROOT` layout).
func (c Config) SandboxDir(sandboxID string) string {
	return filepath.Join(c.ChrootBase, c.ExecBase(), sandboxID)
}

// JailRoot is the chroot root: everything Firecracker opens is relative to it
// (run.sh's "WHY EVERY PATH LOOKS ODD" note).
func (c Config) JailRoot(sandboxID string) string {
	return filepath.Join(c.SandboxDir(sandboxID), "root")
}

// PidFilePath is <chroot-root>/<exec-file-basename>.pid (README constraint 1,
// run.sh's `PIDFILE`).
func (c Config) PidFilePath(sandboxID string) string {
	return filepath.Join(c.JailRoot(sandboxID), c.ExecBase()+".pid")
}

// VsockPath is the HOST-side socket. The config's uds_path is chroot-relative,
// so the dialable path is the jail root joined with it (run.sh's `UDS_HOST`).
func (c Config) VsockPath(sandboxID string) string {
	return filepath.Join(c.JailRoot(sandboxID), strings.TrimPrefix(DefaultVsockArg, "/"))
}

// defaultVsockArg is the demo's uds_path, /fc.sock (run.sh's fc.json `uds_path`).
const defaultVsockArg = "/fc.sock"

// DefaultVsockArg is the demo's uds_path, exported because the boot config writes
// it as the VMM's uds_path and the host side is derived from it.
const DefaultVsockArg = defaultVsockArg

// GuestCID is the demo's guest_cid (run.sh's fc.json `guest_cid`). It is a constant because the
// demo proves CID 3 boots; a per-VM CID would be a new claim.
const GuestCID = 3

// ConsoleArg is the chroot-relative serial_out_path (run.sh's fc.json `serial_out_path`).
const ConsoleArg = "/serial.log"

// serialLogName is serial_out_path without its leading slash: the one console
// file that lives INSIDE the chroot, because the VMM resolves it there.
//
// stderrLogName is the jailer's own stderr, written by launch() OUTSIDE the
// chroot, beside root/ rather than inside it.
const (
	serialLogName = "serial.log"
	stderrLogName = "fc-stderr.log"
)

// SerialLogName is serial_out_path without its leading slash: the console file
// the VMM writes inside the jail root. It is the name the ownership proof and the
// console reader both look for.
const SerialLogName = serialLogName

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

// LogTailLines bounds every quoted log in an error. A boot failure has to
// explain itself; it does not have to paste a megabyte into one line.
const LogTailLines = 40

// ConsoleLogPaths resolves the jail-relative console names from spec to the host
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
func (c Config) ConsoleLogPaths(sandboxID string, names []string) []string {
	if len(names) == 0 {
		names = consoleLogNames
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, filepath.Join(c.ConsoleLogBase(sandboxID, name), name))
	}
	return out
}

// ConsoleLogBase is the directory a jail-relative console name is rooted in.
func (c Config) ConsoleLogBase(sandboxID, name string) string {
	if name == serialLogName {
		return c.JailRoot(sandboxID)
	}
	return c.SandboxDir(sandboxID)
}

// SerialLogPath is the host path of serial_out_path: inside the chroot, because
// the VMM resolves the configured path there.
func (c Config) SerialLogPath(sandboxID string) string {
	return c.ConsoleLogBase(sandboxID, serialLogName) + string(os.PathSeparator) + serialLogName
}

// StderrLogPath is the file launch() redirects the jailer's stderr into. It is
// the base of every boot diagnosis, and it sits OUTSIDE the chroot so it is
// readable by the daemon for as long as the sandbox directory exists.
func (c Config) StderrLogPath(sandboxID string) string {
	return c.ConsoleLogBase(sandboxID, stderrLogName) + string(os.PathSeparator) + stderrLogName
}

// ValidateConsoleLogName accepts only a bare, jail-relative file name.
//
// A caller may choose which files the console scanner looks at, but not where
// they are: the bases are the adapter's, because the adapter is what writes
// them (see consoleLogNames). An absolute path would name a file the VMM never
// writes, and a nested or parent-relative one would select a base the caller
// does not own.
func ValidateConsoleLogName(name string) error {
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

// ErrPidFileMissing is returned when the jailer exits successfully but its pid
// file is absent, empty or not a pid.
//
// It is an error and not a zero ref on purpose: MachineRef 0 is indistinguishable
// from "no machine", and Stop would then be asked to signal pid 0, which is a
// process group.
var ErrPidFileMissing = errors.New("firecracker: jailer pid file missing or unreadable")

// ParsePid turns a pid file's contents into a MachineRef. A pid that is not
// positive is not an identity, so it is rejected rather than returned.
func ParsePid(b []byte) (model.MachineRef, error) {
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
	return model.MachineRef(n), nil
}

// JailerExitError reports a jailer that exited before its pid file appeared. It
// carries the exit code and the tail of the jailer's stderr, which is where
// Firecracker's own startup failure lands: the jailer redirects nothing
// (run.sh's "the jailer redirects nothing" note).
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
