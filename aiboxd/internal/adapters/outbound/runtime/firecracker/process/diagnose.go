package process

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"aiboxd/internal/domain/sandbox/ports"
	"fmt"
	"path/filepath"
	"strings"
)

// This file is the answer to "why did the first real boot leave nothing to
// read". Boot returned nil, the VMM had died on EACCES for vdb, and the create
// compensator then removed the sandbox directory with fc-stderr.log in it
// (domain/sandbox/usecase/create_compensate.go). Diagnosing it needed the source, not the host.
//
// A failed boot's error quotes the tail of what the VMM wrote (JailerExitError,
// built in boot); anything that fails AFTER a successful Boot can ask Diagnose
// whether the process is still alive and what it last said, before teardown
// deletes it.
//
// There is deliberately no logging framework here: a bounded tail in an error
// is enough to explain a failure, and a framework would outlive the need for it.

// Diagnose describes a booted machine's current state for an error raised AFTER
// Boot returned: is the VMM still running, and what did it last write?
//
// It is the exported form, for the optional Diagnoser capability the application
// layer asserts for.
//
// Liveness reuses the shared rule in proc (ProcessExists + IsZombie): a
// signal-0 probe and a /proc/<pid>/status state read. Neither matches argv or a
// command name, so this is not the process-table match README constraint 1
// forbids — the only input is the pid the jailer's pid file named.
func (c *Controller) Diagnose(m ports.Machine) string {
	fm, ok := m.(*boot.Machine)
	if !ok || fm == nil {
		return "cannot diagnose a machine this runtime did not boot"
	}
	var out strings.Builder
	pid := int(fm.Ref())
	switch {
	case pid <= 0:
		fmt.Fprintf(&out, "machine ref %d is not a pid", fm.Ref())
	case !proc.ProcessExists(pid):
		fmt.Fprintf(&out, "pid %d is no longer running: the VMM exited after Boot returned", pid)
	case proc.IsZombie(pid):
		fmt.Fprintf(&out, "pid %d is a zombie: the VMM exited and awaits reaping", pid)
	default:
		fmt.Fprintf(&out, "pid %d is still running", pid)
	}
	// JailDir is the sandbox directory <ChrootBase>/<exec-basename>/<id>; the
	// two log bases hang off it, and this is the adapter that knows that layout.
	if fm.JailDir() != "" {
		id := filepath.Base(fm.JailDir())
		for _, path := range []string{c.cfg.StderrLogPath(id), c.cfg.SerialLogPath(id)} {
			if tail := proc.LogTail(path); tail != "" {
				out.WriteString("\n")
				out.WriteString(tail)
			}
		}
	}
	return out.String()
}
