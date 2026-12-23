package statuscmd

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// defaultProcRoot is the procfs mount production probes read. The lock probe
// takes the root as a parameter so tests can pass their own fixture tree.
const defaultProcRoot = "/proc"

// This file is `status`'s PROBES: the lock file's holder, the listener's state and
// the netns directory's shape.
//
// It is separate because these are the only parts of status that touch the host,
// and every one of them is read-only by construction (a test, TestStatusIsReadOnly,
// pins that). Keeping them together is what lets that guarantee be read in one
// place rather than hunted for across the report.

// --- the lock ----------------------------------------------------------------

// Lock status values: a lock file can be absent, stale (present with no holder)
// or held by a live process.
const (
	lockAbsent = "absent"
	lockStale  = "stale"
	lockHeld   = "held"
)

// LockProbeResult is the observable outcome of probing a lock file. PID is 0
// and UnknownUID is set when the lock IS held but the holder's fds are not
// readable (a different uid, or hidepid), so the report says so rather than
// claiming the lock is free.
type LockProbeResult struct {
	State       string
	PID         int
	UnknownUID  bool
	Description string
}

func newLockProbeResult(state string, pid int, unknown bool) LockProbeResult {
	r := LockProbeResult{State: state, PID: pid, UnknownUID: unknown}
	r.Description = r.describe()
	return r
}

func (s LockProbeResult) describe() string {
	switch s.State {
	case lockHeld:
		if s.UnknownUID {
			return "held (holder's pid is not readable as this uid)"
		}
		return fmt.Sprintf("held by pid %d", s.PID)
	case lockStale:
		return statusStaleLock
	}
	return statusNotRunning
}

// ProbeLock asks whether a process holds an exclusive flock on path, scanning
// procRoot for the holder when it is held.
//
// The lock FILE existing proves nothing: `startupSweepLogged` creates it once with
// O_CREATE and a crash, a `kill -9` and a clean shutdown all leave it behind. Only
// the flock's state distinguishes the three.
//
// The probe itself is a NON-BLOCKING SHARED lock. LOCK_SH succeeds when the flock is
// free and fails with EWOULDBLOCK when an exclusive holder has it, and it cannot
// itself exclude anybody — taking LOCK_EX to ask the question would mean the
// question, unheld, changed the state being inspected.
func ProbeLock(path, procRoot string) LockProbeResult {
	// O_RDONLY: status is read-only and may run as a non-root on a lock file it
	// can read but not write. LOCK_SH only needs a readable descriptor.
	f, err := os.Open(path)
	if err != nil {
		return ClassifyLockOpenError(err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return ClassifyFlockError(err, path, procRoot)
	}
	// We got it, so nobody holds it. Release immediately: this probe must not
	// leave the state it observed changed.
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return newLockProbeResult(lockStale, 0, false)
}

// ClassifyLockOpenError turns an open failure into a lock state. Only ENOENT
// proves the lock is absent; any other failure (EACCES, EPERM, ...) may be a
// live holder this uid cannot open, so it is reported as held-unknown.
func ClassifyLockOpenError(err error) LockProbeResult {
	if os.IsNotExist(err) {
		return newLockProbeResult(lockAbsent, 0, false)
	}
	return newLockProbeResult(lockHeld, 0, true)
}

// ClassifyFlockError turns a failed non-blocking LOCK_SH into a lock state.
// EWOULDBLOCK/EAGAIN means someone holds it exclusively; any other error is
// still held-unknown and never absence.
func ClassifyFlockError(err error, path, procRoot string) LockProbeResult {
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		// SOMEONE holds it exclusively. Find out who, if we may.
		pid, unknown := lockHolder(path, procRoot)
		return newLockProbeResult(lockHeld, pid, unknown)
	}
	return newLockProbeResult(lockHeld, 0, true)
}

// lockHolder finds the pid holding an exclusive flock on path, through
// /proc/<pid>/fd.
//
// There is no other way to name the owner: the flock is not recorded in the file's
// bytes, and the daemon never writes a pid into it. Scanning /proc is what `lsof`
// does for the same reason.
//
// The lookup is conservative: it collects every readable process with a
// write-open fd on path and reports a pid only when that candidate is unambiguous.
// The current process wins if it is a candidate (a same-process holder). Otherwise
// the holder is reported unknown when there are no readable candidates, when more
// than one candidate matches, or when some /proc/<pid>/fd directory is unreadable
// (a different uid, or a hardened /proc mounted with hidepid) — because the true
// holder may be one of the hidden processes, and naming a readable bystander would
// be wrong. A pid directory that vanished between the /proc listing and its fd
// read is skipped, not treated as unreadable.
func lockHolder(path, procRoot string) (pid int, unknown bool) {
	want, err := filepath.Abs(path)
	if err != nil {
		want = path
	}
	if procRoot == "" {
		procRoot = defaultProcRoot
	}

	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return 0, true
	}
	var candidates []int
	sawUnreadable := false
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p, err := strconv.Atoi(e.Name())
		if err != nil || p <= 0 {
			continue
		}
		procDir := filepath.Join(procRoot, e.Name())
		fdDir := filepath.Join(procDir, "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// The process exited between reading /proc and its fd dir.
				continue
			}
			sawUnreadable = true
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			target = stripDeletedSuffix(target)
			if !samePath(target, want) {
				continue
			}
			if !fdOpenForWrite(filepath.Join(procDir, "fdinfo", fd.Name())) {
				continue
			}
			candidates = append(candidates, p)
			break
		}
	}
	for _, p := range candidates {
		if p == os.Getpid() {
			return p, false
		}
	}
	if len(candidates) == 0 || len(candidates) > 1 || sawUnreadable {
		return 0, true
	}
	return candidates[0], false
}

// fdOpenForWrite reports whether /proc/<pid>/fdinfo/<fd> shows the fd open for
// writing (O_WRONLY or O_RDWR). A read-only opener — status's own O_RDONLY probe
// fd included — is not a flock holder candidate.
func fdOpenForWrite(fdinfoPath string) bool {
	b, err := os.ReadFile(fdinfoPath)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "flags:")
		if !ok {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimSpace(rest), 8, 64)
		if err != nil {
			return false
		}
		access := flags & 3
		return access == 1 || access == 2
	}
	return false
}

// stripDeletedSuffix removes the kernel's " (deleted)" marker from an fd
// symlink target so an unlinked lock file still compares equal to its path.
func stripDeletedSuffix(target string) string {
	return strings.TrimSuffix(target, " (deleted)")
}

// samePath compares two paths after resolving symlinks on both, so a /var/run
// symlink to /run matches the /run path /proc reports.
func samePath(a, b string) bool {
	a = stripDeletedSuffix(a)
	b = stripDeletedSuffix(b)
	if a == b {
		return true
	}
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return ra == rb
}

// --- the listener ------------------------------------------------------------

type listenerStatus int

const (
	listenerNotRequested listenerStatus = iota
	listenerOpen
	listenerClosed
)

type listenerState struct{ state listenerStatus }

func (s listenerState) describe(addr string, verbose bool) string {
	if s.state == listenerNotRequested {
		if verbose {
			return "not requested (-" + options.HTTPFlagName() + " is empty: the CLI demo, no socket)"
		}
		return "not requested"
	}
	if s.state == listenerOpen {
		return addr + " (accepting)"
	}
	return addr + " (not accepting)"
}

// probeListener dials the configured address. A refused connection is the answer;
// a timeout would be too, but a listener that is bound accepts a local dial in
// microseconds, so a short timeout only bounds the pathological case.
func probeListener(addr string) listenerState {
	if addr == "" {
		return listenerState{state: listenerNotRequested}
	}
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return listenerState{state: listenerClosed}
	}
	c.Close()
	return listenerState{state: listenerOpen}
}

// --- the netns dir -----------------------------------------------------------

type dirState struct{ present bool }

func (s dirState) describe(dir string) string {
	if s.present {
		return dir
	}
	return dir + " (absent; `run` creates it on first use, as does `ip netns add`)"
}

func probeNetNSDir(dir string) dirState {
	if dir == "" {
		return dirState{present: false}
	}
	fi, err := os.Stat(dir)
	return dirState{present: err == nil && fi.IsDir()}
}
