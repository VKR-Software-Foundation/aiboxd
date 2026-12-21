package boot

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"strings"
)

// This file is the answer to "why did the first real boot leave nothing to
// read". Boot returned nil, the VMM had died on EACCES for vdb, and the create
// compensator then removed the sandbox directory with fc-stderr.log in it
// (domain/sandbox/usecase/create_compensate.go). Diagnosing it needed the source, not the host.
//
// A failed boot's error quotes the tail of what the VMM wrote (JailerExitError,
// built from bootDiagnosis). The post-Boot Diagnose lives in the process
// controller, over the Machine handle Boot returns.
//
// There is deliberately no logging framework here: a bounded tail in an error
// is enough to explain a failure, and a framework would outlive the need for it.

// bootDiagnosis is what a FAILED boot appends to its error: the stderr the
// jailer and the VMM wrote, and the guest console if the VMM got far enough to
// write one.
//
// It takes host paths rather than a machine because at that point there is no
// machine: Boot never got a ref, and the whole point is that the operator must
// not need one.
func bootDiagnosis(stderrPath, serialPath string) string {
	var parts []string
	if tail := proc.LogTail(stderrPath); tail != "" {
		parts = append(parts, tail)
	}
	if tail := proc.LogTail(serialPath); tail != "" {
		parts = append(parts, tail)
	}
	return strings.Join(parts, "\n")
}
