package handlers

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"
)

// SetCommandRunner wires the command use case into a built server.
//
// It is separate from NewSandboxServer because the command use case needs the
// same Deps the create use case was built from, and the router already has a
// signature callers depend on. Before it is called the three command handlers
// answer 501, which is the same answer the route table gives an unserved route:
// the listener starts, every other route works, and the one that cannot work
// says so instead of failing an obscure way.
//
// A nil runner is refused: "no command runner" is a wiring bug that must fail at
// the call that expresses it.
func (d *Deps) SetCommandRunner(run *command.RunCommand) {
	if run == nil {
		panic("daemon: SetCommandRunner needs a run command use case")
	}
	d.Run = run
}

// SetStopRunner wires the stop use case into a built server, for the same reason
// SetCommandRunner exists: the use case needs the Deps the create use case was
// built from, and the constructor signature is already depended on. Before it is
// called the stop route answers 501, not a 500.
func (d *Deps) SetStopRunner(stop *sandbox.StopSandbox) {
	if stop == nil {
		panic("daemon: SetStopRunner needs a stop use case")
	}
	d.Stop = stop
}

// SetDeleteRunner wires the delete use case into a built server, for the same
// reason SetStopRunner exists. Before it is called DELETE /v2/sandboxes/{name}
// answers 501, not a 500.
func (d *Deps) SetDeleteRunner(del *sandbox.DeleteSandbox) {
	if del == nil {
		panic("daemon: SetDeleteRunner needs a delete use case")
	}
	d.Delete = del
}

// SetResumeRunner wires the resume use case into a built server, for the same
// reason SetStopRunner exists. Before it is called GET ?resume=true answers 501
// and a plain GET is unaffected — only the resume path needs the use case.
func (d *Deps) SetResumeRunner(resume *sandbox.ResumeSandbox) {
	if resume == nil {
		panic("daemon: SetResumeRunner needs a resume use case")
	}
	d.Resume = resume
}

// SetForkRunner wires the fork use case into a built server, for the same reason
// SetResumeRunner exists. Before it is called POST /v2/sandboxes/{name}/fork
// answers 501, not a 500.
func (d *Deps) SetForkRunner(fork *sandbox.ForkSandbox) {
	if fork == nil {
		panic("daemon: SetForkRunner needs a fork use case")
	}
	d.Fork = fork
}

// SetSnapshots wires the explicit-snapshot service into a built server, for the
// same reason SetStopRunner exists: the service needs the Deps the create use
// case was built from, and the constructor signature is already depended on.
// Before it is called the four snapshot routes answer 501, not a 500 and not a
// panic.
func (d *Deps) SetSnapshots(snapshots *snapshot.SnapshotService) {
	if snapshots == nil {
		panic("daemon: SetSnapshots needs a snapshot service")
	}
	d.Snapshots = snapshots
}

// SetSessions wires the ended-session catalogue into a built server. Before it
// is called the session list route answers 501, not a 500 and not a panic.
func (d *Deps) SetSessions(sessions *session.Catalogue) {
	if sessions == nil {
		panic("daemon: SetSessions needs a session catalogue")
	}
	d.Sessions = sessions
}

// AttachSessions attaches cat to the repo with a view function reading this
// server's view store, so an epoch advance appends the ended session with the
// fields that session was created with. Called once per process, after the
// restore.
func (d *Deps) AttachSessions(cat *session.Catalogue) {
	if cat == nil {
		panic("daemon: AttachSessions needs a session catalogue")
	}
	cat.Attach(d.Repo, func(id string) session.ViewData {
		return SessionViewData(d.Views, id)
	})
}

// SetGIDPolicy installs the operator's -gid-policy for every sandbox this
// server creates.
//
// Without it every create carries the zero policy (GIDRoot), so a binary started
// with -gid-policy=from-uid would still hand the guest a root-group container
// for every SDK-created sandbox, with nothing reporting the mismatch.
//
// It takes kernel.UserGroupPolicy rather than importing internal/domain: the value
// is carried by sandbox.CreateCommand.GIDPolicy, this package already depends on
// app, and a new first-class dependency here is a decision this change is not
// making.
func (d *Deps) SetGIDPolicy(policy kernel.UserGroupPolicy) { d.GIDPolicy = policy }

// SetDNS installs the resolved guest resolver list for every sandbox this server
// creates.
//
// The list is resolution output (-dns, AIBOXD_DNS, or derived from the host),
// stored as a COPY: the slice outlives the call, and a caller that reused its
// buffer would otherwise change the resolver every later sandbox receives.
//
// Without this install every SDK-created sandbox would carry no resolver and the
// use case would refuse the create — loudly, which is the intended behaviour for
// a daemon that resolved none. It is never silently replaced by a default.
func (d *Deps) SetDNS(servers []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if servers == nil {
		d.DNS = nil
		return
	}
	d.DNS = append([]string(nil), servers...)
}

// SetAuthToken replaces the shared bearer token read by the handlers that
// report or re-check it.
func (d *Deps) SetAuthToken(token string) {
	d.mu.Lock()
	d.Token = token
	d.mu.Unlock()
}
