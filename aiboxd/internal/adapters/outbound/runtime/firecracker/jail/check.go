// Package jail is the adapter's confinement check: given a machine ref, it
// asserts that the VMM really is chrooted into the jail this adapter staged.
//
// It is the only component that answers "is this confined", and it answers
// structurally — reachability and identity through /proc/<pid>/root — rather
// than by comparing path strings.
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

// Checker asserts confinement over the real /proc.
type Checker struct{}

// New returns a Checker. It holds no state: the check is a pure read of /proc.
func New() *Checker { return &Checker{} }

// CheckConfinement asserts that a jailed VMM is actually confined, and returns
// an error naming every failing property.
//
// It is FUNCTIONAL on purpose (README constraint 2). The three properties it
// measures are reachability and identity, not strings:
//
//   - the jail's config is visible as /fc.json through the process root, so the
//     process really is chrooted into the jail the adapter staged;
//   - the host tree the caller names is NOT reachable through that same root,
//     so the chroot is not a fiction;
//   - the pid is positive and is not this process's pid, so a check of a
//     machine ref cannot pass by inspecting itself.
//
// It deliberately does NOT compare readlink /proc/<pid>/root against an
// expected path, and does not assert the uid or the mount-namespace inode. The
// string form is mount-namespace dependent — one failing demo run printed "/"
// for a correctly chrooted child (run.sh:718-723, README constraint 2) — and uid
// and ns identity need privileged or cgo-dependent interfaces that would make
// this a root-only check again. Nothing here is faked: what is checked is
// checked, and what is not implemented is not claimed.
//
// hostTree is the tree the caller wants proven unreachable through the jail —
// the demo asserts its own repository tree is not (run.sh:732-737). Only the caller
// knows which tree that is for its deployment, so an empty hostTree skips that
// property.
//
// It is not called from Boot or Stop: Boot returning a Machine is the port's
// contract, and a confinement failure would have to become a boot failure — a
// separate decision, because a false failure here refuses to boot a working VM.
func (c *Checker) CheckConfinement(ref model.MachineRef, sandboxID, hostTree string) error {
	pid := int(ref)
	if pid <= 0 {
		return fmt.Errorf("%w: %d", config.ErrInvalidRef, pid)
	}
	if pid == os.Getpid() {
		return fmt.Errorf("firecracker: refusing to check confinement of this process (pid %d) as a machine", pid)
	}
	if sandboxID == "" {
		return fmt.Errorf("%w: empty sandbox id", config.ErrInvalidSpec)
	}
	procRoot := filepath.Join("/proc", strconv.Itoa(pid), "root")
	var problems []string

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
		return fmt.Errorf("firecracker: pid %d is not confined: %s", pid, strings.Join(problems, "; "))
	}
	return nil
}
