package sweep

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// procRoot is the procfs mount the lock-holder lookup reads. Tests point it at
// a fake tree through SetTestProcRoot so the lookup does not depend on the
// host's real processes.
var (
	procRootMu sync.RWMutex
	procRoot   = "/proc"
)

func procRootPath() string {
	procRootMu.RLock()
	defer procRootMu.RUnlock()
	return procRoot
}

// SetTestProcRoot points procRoot at a test's own tree and returns a func that
// restores the previous root. An empty root restores the default /proc.
func SetTestProcRoot(root string) func() {
	if root == "" {
		root = "/proc"
	}
	procRootMu.Lock()
	prev := procRoot
	procRoot = root
	procRootMu.Unlock()
	return func() {
		procRootMu.Lock()
		procRoot = prev
		procRootMu.Unlock()
	}
}

// systemdLockHeldError reports a held chroot-base lock whose holder is a
// systemd service, naming the unit and the commands that inspect or restart it.
type systemdLockHeldError struct {
	pid   int
	unit  string
	user  bool
	path  string
	cause error
}

func (e *systemdLockHeldError) Error() string {
	if e.user {
		return fmt.Sprintf("aiboxd is already running as systemd user unit %s (pid %d); use systemctl --user status %s or systemctl --user restart %s (lock: %s)", e.unit, e.pid, e.unit, e.unit, e.path)
	}
	if e.unit == "aiboxd.service" {
		return fmt.Sprintf("aiboxd is already running as a systemd service (pid %d); use systemctl status aiboxd or systemctl restart aiboxd (lock: %s)", e.pid, e.path)
	}
	return fmt.Sprintf("aiboxd is already running as systemd unit %s (pid %d); use systemctl status %s or systemctl restart %s (lock: %s)", e.unit, e.pid, e.unit, e.unit, e.path)
}

func (e *systemdLockHeldError) Unwrap() error {
	if e.cause != nil {
		return e.cause
	}
	return ErrLockHeld
}

// canonicalLockPath resolves p to an absolute, symlink-free path so an fd
// symlink target and the lock path compare equal.
func canonicalLockPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// systemdServiceUnit returns the LAST cgroup path segment ending in ".service"
// across the cgroup file's lines, or "" when there is none. The leaf matters:
// a user unit cgroup nests user@1000.service above the actual aiboxd.service.
func systemdServiceUnit(cgroup []byte) string {
	unit := ""
	for _, line := range strings.Split(string(cgroup), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) < 3 {
			continue
		}
		for _, seg := range strings.Split(fields[2], "/") {
			if strings.HasSuffix(seg, ".service") {
				unit = seg
			}
		}
	}
	return unit
}

// systemdServiceUser reports whether the cgroup path is under /user.slice/,
// which means the unit belongs to a per-user systemd manager.
func systemdServiceUser(cgroup []byte) bool {
	for _, line := range strings.Split(string(cgroup), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) < 3 {
			continue
		}
		if strings.Contains(fields[2], "/user.slice/") {
			return true
		}
	}
	return false
}

// procCandidate is one process the holder scan matched.
type procCandidate struct {
	pid  int
	unit string
	user bool
	comm string
}

// fdOpenedForWrite reports whether the fdinfo file names a descriptor opened
// O_WRONLY or O_RDWR. Unreadable or malformed fdinfo is not a writable opener.
func fdOpenedForWrite(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "flags:") {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "flags:")), 8, 64)
		if err != nil {
			return false
		}
		return flags&3 == 1 || flags&3 == 2
	}
	return false
}

// systemdLockHolder looks through procRoot for a process holding an fd on
// lockPath whose cgroup names a systemd .service unit. Unreadable entries and
// read-only openers are skipped. Multiple writable openers are resolved only
// when exactly one has comm "aiboxd".
func systemdLockHolder(lockPath string) (pid int, unit string, user bool, ok bool) {
	root := procRootPath()
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, "", false, false
	}
	want := canonicalLockPath(lockPath)
	var candidates []procCandidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		n, err := strconv.Atoi(entry.Name())
		if err != nil || n <= 0 || n == os.Getpid() {
			continue
		}
		pidDir := filepath.Join(root, entry.Name())
		fdDir := filepath.Join(pidDir, "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		holds := false
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			target = strings.TrimSuffix(target, " (deleted)")
			if canonicalLockPath(target) != want {
				continue
			}
			if !fdOpenedForWrite(filepath.Join(pidDir, "fdinfo", fd.Name())) {
				continue
			}
			holds = true
			break
		}
		if !holds {
			continue
		}
		cgroup, err := os.ReadFile(filepath.Join(pidDir, "cgroup"))
		if err != nil {
			continue
		}
		u := systemdServiceUnit(cgroup)
		if u == "" {
			continue
		}
		commBytes, _ := os.ReadFile(filepath.Join(pidDir, "comm"))
		candidates = append(candidates, procCandidate{
			pid:  n,
			unit: u,
			user: systemdServiceUser(cgroup),
			comm: strings.TrimSpace(string(commBytes)),
		})
	}
	switch len(candidates) {
	case 0:
		return 0, "", false, false
	case 1:
		c := candidates[0]
		return c.pid, c.unit, c.user, true
	default:
		var aiboxd []procCandidate
		for _, c := range candidates {
			if c.comm == "aiboxd" {
				aiboxd = append(aiboxd, c)
			}
		}
		if len(aiboxd) == 1 {
			c := aiboxd[0]
			return c.pid, c.unit, c.user, true
		}
		return 0, "", false, false
	}
}

// systemdServiceProcess is the permission-error fallback: a non-root process
// cannot read /proc/<pid>/fd of the root daemon, but comm and cgroup are
// world-readable. It matches processes whose comm is "aiboxd" and whose cgroup
// names a systemd .service unit. Multiple matches are accepted only when they
// all share one unit.
func systemdServiceProcess() (pid int, unit string, user bool, ok bool) {
	root := procRootPath()
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, "", false, false
	}
	var candidates []procCandidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		n, err := strconv.Atoi(entry.Name())
		if err != nil || n <= 0 || n == os.Getpid() {
			continue
		}
		pidDir := filepath.Join(root, entry.Name())
		commBytes, err := os.ReadFile(filepath.Join(pidDir, "comm"))
		if err != nil || strings.TrimSpace(string(commBytes)) != "aiboxd" {
			continue
		}
		cgroup, err := os.ReadFile(filepath.Join(pidDir, "cgroup"))
		if err != nil {
			continue
		}
		u := systemdServiceUnit(cgroup)
		if u == "" {
			continue
		}
		candidates = append(candidates, procCandidate{
			pid:  n,
			unit: u,
			user: systemdServiceUser(cgroup),
			comm: "aiboxd",
		})
	}
	if len(candidates) == 0 {
		return 0, "", false, false
	}
	first := candidates[0]
	for _, c := range candidates[1:] {
		if c.unit != first.unit || c.user != first.user {
			return 0, "", false, false
		}
	}
	return first.pid, first.unit, first.user, true
}

// SystemdServiceProcessForTest exposes the permission-error proc scan to the
// sibling tests package, which cannot see unexported identifiers.
func SystemdServiceProcessForTest() (pid int, unit string, user bool, ok bool) {
	return systemdServiceProcess()
}
