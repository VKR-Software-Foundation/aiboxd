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
	"sync"
	"syscall"
	"time"
)

// procRoot is the procfs mount the lock-holder lookup reads. Tests point it at
// a fake tree through SetTestProcRootForTest so the lookup does not depend on
// the host's real processes.
var (
	procRootMu sync.RWMutex
	procRoot   = "/proc"
)

func procRootPath() string {
	procRootMu.RLock()
	defer procRootMu.RUnlock()
	return procRoot
}

// This file is `status`'s PROBES: the lock file's holder, the listener's state and
// the netns directory's shape.
//
// It is separate because these are the only parts of status that touch the host,
// and every one of them is read-only by construction (a test, TestStatusIsReadOnly,
// pins that). Keeping them together is what lets that guarantee be read in one
// place rather than hunted for across the report.

// --- the lock ----------------------------------------------------------------

type lockStatus int

const (
	lockAbsent lockStatus = iota
	lockStale
	lockHeld
)

type lockState struct {
	state lockStatus
	pid   int
	// unknownUID is set when the lock IS held but the holder's fds are not
	// readable (a different uid, or hidepid). pid is then 0 and the report says
	// so rather than claiming the lock is free.
	unknownUID bool
}

func (s lockState) describe() string {
	switch s.state {
	case lockHeld:
		if s.unknownUID {
			return "held (holder's pid is not readable as this uid)"
		}
		return fmt.Sprintf("held by pid %d", s.pid)
	case lockStale:
		return statusStaleLock
	}
	return statusNotRunning
}

// probeLock asks whether a process holds an exclusive flock on path.
//
// The lock FILE existing proves nothing: `startupSweepLogged` creates it once with
// O_CREATE and a crash, a `kill -9` and a clean shutdown all leave it behind. Only
// the flock's state distinguishes the three.
//
// The probe itself is a NON-BLOCKING SHARED lock. LOCK_SH succeeds when the flock is
// free and fails with EWOULDBLOCK when an exclusive holder has it, and it cannot
// itself exclude anybody — taking LOCK_EX to ask the question would mean the
// question, unheld, changed the state being inspected.
func probeLock(path string) lockState {
	// O_RDONLY: status is read-only and may run as a non-root on a lock file it
	// can read but not write. LOCK_SH only needs a readable descriptor.
	f, err := os.Open(path)
	if err != nil {
		return classifyLockOpenError(err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return classifyFlockError(err, path)
	}
	// We got it, so nobody holds it. Release immediately: this probe must not
	// leave the state it observed changed.
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return lockState{state: lockStale}
}

// classifyLockOpenError turns an open failure into a lock state. Only ENOENT
// proves the lock is absent; any other failure (EACCES, EPERM, ...) may be a
// live holder this uid cannot open, so it is reported as held-unknown.
func classifyLockOpenError(err error) lockState {
	if os.IsNotExist(err) {
		return lockState{state: lockAbsent}
	}
	return lockState{state: lockHeld, unknownUID: true}
}

// classifyFlockError turns a failed non-blocking LOCK_SH into a lock state.
// EWOULDBLOCK/EAGAIN means someone holds it exclusively; any other error is
// still held-unknown and never absence.
func classifyFlockError(err error, path string) lockState {
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		// SOMEONE holds it exclusively. Find out who, if we may.
		pid, unknown := lockHolder(path)
		return lockState{state: lockHeld, pid: pid, unknownUID: unknown}
	}
	return lockState{state: lockHeld, unknownUID: true}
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
func lockHolder(path string) (pid int, unknown bool) {
	want, err := filepath.Abs(path)
	if err != nil {
		want = path
	}

	root := procRootPath()
	entries, err := os.ReadDir(root)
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
		procDir := filepath.Join(root, e.Name())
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

func (s listenerState) describe(addr string) string {
	if s.state == listenerNotRequested {
		return "not requested (-" + options.HTTPFlagName() + " is empty: the CLI demo, no socket)"
	}
	if s.state == listenerOpen {
		return addr + " accepting"
	}
	return addr + " NOT accepting"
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
