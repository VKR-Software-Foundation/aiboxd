// Package jail is the adapter's confinement check: given a machine ref, it
// asserts that the VMM really is chrooted into the jail this adapter staged and
// running with the jailer's configured identity.
//
// It is the only component that answers "is this confined", and it answers
// structurally — reachability and identity through /proc/<pid> — rather than by
// comparing path strings.
package jail

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/domain/sandbox/model"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrNotConfined is wrapped by every measured confinement failure: a dead or
// self pid, a missing jail config, a reachable host tree, a uid/gid mismatch, or
// a shared mount namespace.
var ErrNotConfined = errors.New("firecracker: machine is not confined")

// Checker asserts confinement over a proc filesystem (the real /proc in
// production).
type Checker struct {
	// ProcRoot is the filesystem /proc is mounted on. Empty means "/proc".
	// It is exported only so a test can point the check at a fixture tree:
	// no unprivileged test can chroot a child into a jail, and the check's
	// safety property is that every probe's call is present in the sequence.
	ProcRoot string
	// RunUID and RunGID are the uid and gid the jailer must have dropped to.
	RunUID uint32
	RunGID uint32
}

// New returns a Checker for a VMM configured to run as runUID:runGID over the
// real /proc. It holds no other state: the check is a pure read.
func New(runUID, runGID uint32) *Checker {
	return &Checker{ProcRoot: "/proc", RunUID: runUID, RunGID: runGID}
}

func (c *Checker) procRoot() string {
	if c.ProcRoot == "" {
		return "/proc"
	}
	return c.ProcRoot
}

// CheckConfinement asserts that a jailed VMM is actually confined, and returns
// an error naming every failing property. It is read-only and side-effect free.
//
// It is a POST-START verification over /proc, enforced by Boot after the
// jailer's pid file names the VMM and before a Machine is returned. It is
// deliberately not called from Stop: Stop must stay safe for an already-exited
// VM (README constraint 2).
//
// The properties it measures are reachability and identity, not path strings:
//
//   - the sandbox id is valid under config.ValidateSandboxID;
//   - the pid is positive, alive (its /proc/<pid>/status is readable) and is
//     not this process's pid, so a check of a machine ref cannot pass by
//     inspecting itself;
//   - all four ids on the process's Uid: and Gid: lines (real, effective,
//     saved and filesystem) match the configured run uid and gid, and none of
//     the uids is root, so the jailer really dropped privilege — a setuid-root
//     binary or a jailer that dropped only the real id is refused; a Uid: or
//     Gid: line that does not carry exactly four integers is rejected;
//   - /proc/<pid>/ns/mnt differs from /proc/self/ns/mnt, so the process is in
//     its own mount namespace rather than the host's;
//   - the jail's config is visible as /fc.json through the process root, so the
//     process really is chrooted into the jail the adapter staged;
//   - the host tree the caller names is NOT reachable through that same root,
//     so the chroot is not a fiction.
//
// It deliberately does NOT compare readlink /proc/<pid>/root against an
// expected path: the string form is mount-namespace dependent — one failing
// demo run printed "/" for a correctly chrooted child (run.sh:718-723, README
// constraint 2).
//
// hostTree is the tree the caller wants proven unreachable through the jail —
// the demo asserts its own repository tree is not (run.sh:732-737). Only the
// caller knows which tree that is for its deployment, so an empty hostTree
// skips that property.
func (c *Checker) CheckConfinement(ref model.MachineRef, sandboxID, hostTree string) error {
	pid := int(ref)
	if pid <= 0 {
		return fmt.Errorf("%w: %d", config.ErrInvalidRef, pid)
	}
	if pid == os.Getpid() {
		return fmt.Errorf("%w: refusing to check confinement of this process (pid %d) as a machine", ErrNotConfined, pid)
	}
	if err := config.ValidateSandboxID(sandboxID); err != nil {
		return fmt.Errorf("firecracker: confinement check refused invalid sandbox id: %w", err)
	}

	root := c.procRoot()
	procDir := filepath.Join(root, strconv.Itoa(pid))
	procRoot := filepath.Join(procDir, "root")
	var problems []string

	status, err := os.ReadFile(filepath.Join(procDir, "status"))
	if err != nil {
		return fmt.Errorf("%w: pid %d is not alive or its status cannot be read at %s/status: %v",
			ErrNotConfined, pid, procDir, err)
	}
	uids, gids, err := parseStatusIDs(status)
	if err != nil {
		problems = append(problems, fmt.Sprintf("cannot read uid/gid from %s/status: %v", procDir, err))
	} else {
		for i, name := range statusIDNames {
			if uids[i] == 0 {
				problems = append(problems,
					fmt.Sprintf("%s uid is 0 (root), but the jailer must drop to a non-root uid", name))
			}
			if uids[i] != c.RunUID {
				problems = append(problems,
					fmt.Sprintf("%s uid is %d, want the run uid %d", name, uids[i], c.RunUID))
			}
			if gids[i] != c.RunGID {
				problems = append(problems,
					fmt.Sprintf("%s gid is %d, want the run gid %d", name, gids[i], c.RunGID))
			}
		}
	}

	procMntNS, err := os.Readlink(filepath.Join(procDir, "ns", "mnt"))
	if err != nil {
		problems = append(problems,
			fmt.Sprintf("cannot read the process mount namespace %s/ns/mnt: %v", procDir, err))
	} else {
		hostMntNS, hostErr := os.Readlink(filepath.Join(root, "self", "ns", "mnt"))
		if hostErr != nil {
			problems = append(problems,
				fmt.Sprintf("cannot read the host mount namespace %s/self/ns/mnt: %v", root, hostErr))
		} else if procMntNS == hostMntNS {
			problems = append(problems,
				fmt.Sprintf("the process shares the host mount namespace (%s), so it is not in a private mount namespace", procMntNS))
		}
	}

	if _, err := os.Stat(filepath.Join(procRoot, "fc.json")); err != nil {
		problems = append(problems,
			fmt.Sprintf("the jail config is not visible as %s/fc.json, so the process is not chrooted into the jail it was staged in", procRoot))
	}
	if hostTree != "" {
		if _, err := os.Stat(filepath.Join(procRoot, hostTree)); err == nil {
			problems = append(problems,
				fmt.Sprintf("the host tree %s is reachable through %s, so the process is not confined", hostTree, procRoot))
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
			problems = append(problems, fmt.Sprintf("cannot decide whether %s is reachable through %s: %v", hostTree, procRoot, err))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: pid %d: %s", ErrNotConfined, pid, strings.Join(problems, "; "))
	}
	return nil
}

// statusIDNames labels the four values on a /proc/<pid>/status Uid: or Gid:
// line, in the order the kernel prints them.
var statusIDNames = [4]string{"real", "effective", "saved", "filesystem"}

// parseStatusIDs reads all four uid and gid values from /proc/<pid>/status,
// whose Uid:/Gid: lines carry real, effective, saved and filesystem ids. A line
// that does not carry exactly four decimal integers is an error: the caller
// must never fall back to checking only the first value.
func parseStatusIDs(status []byte) (uids, gids [4]uint32, err error) {
	var haveUID, haveGID bool
	for _, line := range strings.Split(string(status), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] != "Uid:" && fields[0] != "Gid:" {
			continue
		}
		values := fields[1:]
		if len(values) != len(statusIDNames) {
			return [4]uint32{}, [4]uint32{}, fmt.Errorf(
				"%s line %q has %d values, want %d (real effective saved filesystem)",
				fields[0], line, len(values), len(statusIDNames))
		}
		var parsed [4]uint32
		for i, raw := range values {
			v, perr := strconv.ParseUint(raw, 10, 32)
			if perr != nil {
				return [4]uint32{}, [4]uint32{}, fmt.Errorf("parse %s line %q: %w", fields[0], line, perr)
			}
			parsed[i] = uint32(v)
		}
		if fields[0] == "Uid:" {
			uids, haveUID = parsed, true
		} else {
			gids, haveGID = parsed, true
		}
	}
	if !haveUID || !haveGID {
		return [4]uint32{}, [4]uint32{}, errors.New("status has no Uid:/Gid: lines")
	}
	return uids, gids, nil
}
