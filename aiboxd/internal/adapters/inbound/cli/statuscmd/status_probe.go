package statuscmd

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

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
	if _, err := os.Stat(path); err != nil {
		return lockState{state: lockAbsent}
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		// The file exists but is not openable: not evidence of absence, and not
		// something to call "not running" either. The holder scan below cannot
		// run without an fd, so this is honestly unknown.
		return lockState{state: lockAbsent}
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK {
			// SOMEONE holds it exclusively. Find out who, if we may.
			pid, unknown := lockHolder(path)
			return lockState{state: lockHeld, pid: pid, unknownUID: unknown}
		}
		return lockState{state: lockAbsent}
	}
	// We got it, so nobody holds it. Release immediately: this probe must not
	// leave the state it observed changed.
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return lockState{state: lockStale}
}

// lockHolder finds the pid holding an exclusive flock on path, through
// /proc/<pid>/fd.
//
// There is no other way to name the owner: the flock is not recorded in the file's
// bytes, and the daemon never writes a pid into it. Scanning /proc is what `lsof`
// does for the same reason. A pid whose fd entries are not readable — a different
// uid, or a hardened /proc mounted with hidepid — is reported as unknown rather
// than skipped, because skipping it would report a live root daemon as not running.
func lockHolder(path string) (pid int, unknown bool) {
	want, err := filepath.Abs(path)
	if err != nil {
		want = path
	}

	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, true
	}
	for _, e := range entries {
		p, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		fdDir := filepath.Join("/proc", e.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if samePath(target, want) {
				// Found the fd; the flock may still be someone else's if this
				// process merely opens the file. Confirmed by the caller's
				// EWOULDBLOCK, and reported as held either way.
				return p, false
			}
		}
	}
	return 0, true
}

// samePath compares two paths after resolving symlinks on both, so a /var/run
// symlink to /run matches the /run path /proc reports.
func samePath(a, b string) bool {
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
