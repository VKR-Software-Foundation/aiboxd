// Package command is a domain slice:
// it owns executing one process in an already-ready sandbox.
// It may depend on the standard library, shared/kernel, the sandbox aggregate and its own layers; the rule is enforced by internal/domain/command/tests/imports_test.go.
// Package command owns EXECUTING one process in an already-ready sandbox: the
// buffered verb (ExecProcess), the streaming verb (RunCommand) and the value
// types and ports they exchange with the guest.
//
// The slice is split behind this facade: ports/ holds Command, ExecResult, the
// ExecAgent/ExecStreamer/StdinWriter interfaces and Deps; store/ holds the
// command record, registry and stdin ledger; usecase/ holds ExecProcess and
// RunCommand. This root package re-exports their names and holds no logic.
//
// # What it owns
//
//   - Command, ExecResult, ExecStream and the ports a caller uses to drive a
//     guest process (ExecAgent, ExecStreamer, StdinWriter).
//   - The state guard a command obeys: only a Ready sandbox may exec, and a
//     sandbox that left Ready mid-command answers with its STATE, which is the
//     resume signal the HTTP layer maps to 410. That rule is not restated here —
//     it forwards to sandbox.Assess — but the POST-FAILURE rule (re-read and
//     answer the state, not the transport error) is this package's.
//
// # What it does not own
//
// The lifecycle. A command does not boot, stop, preserve or snapshot: those are
// internal/domain/sandbox's, and this package only READS the aggregate the lifecycle
// owns. It does not own the wire DTOs either: a command use case that decoded a
// request has re-grown the adapter this split exists to delete.
//
// # Why the ports live here and not in a shared ports package
//
// The same reasoning that put the lifecycle ports in internal/domain/sandbox: a port
// belongs to the slice that CALLS it, so a port declared anywhere else is a
// capability two slices can reach. ExecAgent and ExecStreamer are called only by
// the command verbs, so they live in ports/.
package command
