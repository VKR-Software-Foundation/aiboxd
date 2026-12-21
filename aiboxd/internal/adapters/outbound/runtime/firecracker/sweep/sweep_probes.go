package sweep

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"errors"
	"fmt"
	"os"
)

// procProbes is SweepProbes over the real /proc and the real pid file.
//
// It carries the adapter's exec basename because the proof needs it (probe 2)
// and because a probe interface that reached for package state would make two
// runtimes in one process interfere. It is built per sweep from the config, so
// there is one source of truth for the name.
type procProbes struct {
	execBase string
}

// ReadPidFile returns the pid the jailer wrote. A missing file is
// ErrPidFileAbsent; a file that exists but is not a pid keeps
// config.ErrPidFileMissing from config.ParsePid, so the two litter classes stay
// distinguishable.
func (procProbes) ReadPidFile(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, ErrPidFileAbsent
		}
		return 0, fmt.Errorf("read pid file %s: %w", path, err)
	}
	ref, err := config.ParsePid(data)
	if err != nil {
		return 0, err
	}
	return int(ref), nil
}

// Alive reports whether pid is signalable. EPERM means it exists under another
// uid, which is not gone.
func (procProbes) Alive(pid int) bool { return proc.ProcessExists(pid) }

// Zombie reports whether pid has exited and awaits reaping. A zombie is a
// liveness fact, never an identity.
func (procProbes) Zombie(pid int) bool { return proc.IsZombie(pid) }

// ProveOwns is the ownership proof, with the exec basename this probe was built
// with.
func (p procProbes) ProveOwns(pid int, jailRoot string) error {
	return ProveOwnsJail(pid, jailRoot, p.execBase)
}

var _ SweepProbes = procProbes{}

// killSingle SIGKILLs one pid and maps "already gone" to success, exactly as
// proc.Kill does. It is a SINGLE pid, never a process group: the ref is the
// jailer's pid file, and signalling -pid would take out whatever else shares the
// group.
//
// It is a package function rather than a Sweeper method so the sweep's kill
// count cannot accidentally become a group kill by reusing a helper that later
// grows that meaning.
func killSingle(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("%w: %d", config.ErrInvalidRef, pid)
	}
	return proc.Kill(pid, "sweep: kill")
}
