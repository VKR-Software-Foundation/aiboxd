package fake

import (
	"context"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// Agent fakes the in-guest control channel.
type Agent struct {
	Rec *Recorder

	readyErr     error
	provisionErr error
	execErr      error
	resumeErr    error
	syncErr      error
	signalErr    error
	execResult   command.ExecResult

	readyCalls     int
	provisionCalls int
	resumeCalls    int
	syncCalls      int
	specs          []sandbox.GuestSpec
	resumeSpecs    []sandbox.GuestSpec
	execs          []command.Command
	signals        []SignalCall
}

// SignalCall is one recorded Signal invocation: the guest key and the number
// the caller sent.
type SignalCall struct {
	ExecID string
	Signal int
}

func NewAgent(rec *Recorder) *Agent {
	return &Agent{Rec: rec, execResult: command.ExecResult{ExitCode: 0, Stdout: []byte("ok\n")}}
}

// FailReady makes every subsequent WaitReady return err.
func (a *Agent) FailReady(err error) { a.readyErr = err }

// FailProvision makes every subsequent Provision return err.
func (a *Agent) FailProvision(err error) { a.provisionErr = err }

// FailExec makes every subsequent Exec return err.
func (a *Agent) FailExec(err error) { a.execErr = err }

// FailResume makes every subsequent Resume return err.
func (a *Agent) FailResume(err error) { a.resumeErr = err }

// FailSync makes every subsequent Sync return err.
func (a *Agent) FailSync(err error) { a.syncErr = err }

// FailSignal makes every subsequent Signal return err.
func (a *Agent) FailSignal(err error) { a.signalErr = err }

// SetExecResult changes what a successful Exec returns.
func (a *Agent) SetExecResult(r command.ExecResult) { a.execResult = r }

func (a *Agent) WaitReady(_ context.Context, m sandbox.Machine) error {
	a.Rec.Record("agent.WaitReady")
	a.readyCalls++
	return a.readyErr
}

// Provision records the call and the spec it was given, so a test can assert
// both ordering against WaitReady and that the guest identity came from the app
// rather than from the machine.
func (a *Agent) Provision(_ context.Context, _ sandbox.Machine, spec sandbox.GuestSpec) error {
	a.Rec.Record("agent.Provision")
	a.provisionCalls++
	a.specs = append(a.specs, spec)
	return a.provisionErr
}

// Resume records the call and the spec, exactly as Provision does, and does NOT
// reset any fake state: a resume restores the same sandbox to a fresh VM, so a
// fake that cleared its own filesystem would hide a resume that lost the writable.
// ProvisionCalls stays at zero, so a test can tell "the resume re-provisioned the
// guest" from "a create ran".
func (a *Agent) Resume(_ context.Context, _ sandbox.Machine, spec sandbox.GuestSpec) error {
	a.Rec.Record("agent.Resume")
	a.resumeCalls++
	a.resumeSpecs = append(a.resumeSpecs, spec)
	return a.resumeErr
}

// Sync records the call. There is no fake filesystem to flush; the call is the
// contract, and the app's ORDER against stop is what a test asserts.
func (a *Agent) Sync(_ context.Context, _ sandbox.Machine) error {
	a.Rec.Record("agent.Sync")
	a.syncCalls++
	return a.syncErr
}

func (a *Agent) Exec(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecResult, error) {
	a.Rec.Record("agent.Exec")
	a.execs = append(a.execs, cmd)
	if a.execErr != nil {
		return command.ExecResult{}, a.execErr
	}
	return a.execResult, nil
}

// Signal records the explicit kill it was asked to deliver.
func (a *Agent) Signal(_ context.Context, _ sandbox.Machine, execID string, signal int) error {
	a.Rec.Record("agent.Signal")
	a.signals = append(a.signals, SignalCall{ExecID: execID, Signal: signal})
	return a.signalErr
}

// Signals returns the recorded Signal calls, in order.
func (a *Agent) Signals() []SignalCall {
	out := make([]SignalCall, len(a.signals))
	copy(out, a.signals)
	return out
}

// ReadyCalls counts WaitReady invocations.
func (a *Agent) ReadyCalls() int { return a.readyCalls }

// ProvisionCalls counts Provision invocations.
func (a *Agent) ProvisionCalls() int { return a.provisionCalls }

// ResumeCalls counts Resume invocations.
func (a *Agent) ResumeCalls() int { return a.resumeCalls }

// SyncCalls counts Sync invocations.
func (a *Agent) SyncCalls() int { return a.syncCalls }

// ResumeSpecs returns the GuestSpecs passed to Resume, in order.
func (a *Agent) ResumeSpecs() []sandbox.GuestSpec {
	out := make([]sandbox.GuestSpec, len(a.resumeSpecs))
	copy(out, a.resumeSpecs)
	return out
}

// Specs returns the GuestSpecs passed to Provision, in order.
func (a *Agent) Specs() []sandbox.GuestSpec {
	out := make([]sandbox.GuestSpec, len(a.specs))
	copy(out, a.specs)
	return out
}

// Execs returns the commands passed to Exec, in order.
func (a *Agent) Execs() []command.Command {
	out := make([]command.Command, len(a.execs))
	copy(out, a.execs)
	return out
}

// The fake agent satisfies BOTH halves of the split port, like kata's: one
// adapter, two interfaces, each slice asserting only what it consumes.
var (
	_ sandbox.GuestAgent       = (*Agent)(nil)
	_ command.ExecAgent        = (*Agent)(nil)
	_ command.ProcessSignaller = (*Agent)(nil)
)
