package daemon

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"

	"aiboxd/internal/adapters/inbound/daemon/views"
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
func (s *Server) SetCommandRunner(run *command.RunCommand) {
	if run == nil {
		panic("daemon: SetCommandRunner needs a run command use case")
	}
	s.deps.Run = run
}

// SetStopRunner wires the stop use case into a built server, for the same reason
// SetCommandRunner exists: the use case needs the Deps the create use case was
// built from, and the constructor signature is already depended on. Before it is
// called the stop route answers 501, not a 500.
func (s *Server) SetStopRunner(stop *sandbox.StopSandbox) {
	if stop == nil {
		panic("daemon: SetStopRunner needs a stop use case")
	}
	s.deps.Stop = stop
}

// SetResumeRunner wires the resume use case into a built server, for the same
// reason SetStopRunner exists. Before it is called GET ?resume=true answers 501
// and a plain GET is unaffected — only the resume path needs the use case.
func (s *Server) SetResumeRunner(resume *sandbox.ResumeSandbox) {
	if resume == nil {
		panic("daemon: SetResumeRunner needs a resume use case")
	}
	s.deps.Resume = resume
}

// SetSnapshots wires the explicit-snapshot service into a built server, for the
// same reason SetStopRunner exists: the service needs the Deps the create use
// case was built from, and the constructor signature is already depended on.
// Before it is called the four snapshot routes answer 501, not a 500 and not a
// panic.
func (s *Server) SetSnapshots(snapshots *snapshot.SnapshotService) {
	if snapshots == nil {
		panic("daemon: SetSnapshots needs a snapshot service")
	}
	s.deps.Snapshots = snapshots
}

// SetFileSystem wires the guest control channel the fs/write, fs/read and
// fs/mkdir routes run their commands on, plus the machine registry that resolves
// a sandbox's ref to it.
//
// It replaces SetFileWriter, which wired a separate command.FileWriter that
// delivered bytes with kata CopyFile into the GUEST's shared directory. That
// directory is not in any container's mount namespace, so the copy succeeded and
// the file never appeared at the requested path. All three fs routes now go
// through the one channel that execs INSIDE the container.
//
// A nil agent is refused: the alternative is a 500 on every request, which is a
// wiring bug reported as a client error. Before this is called all three routes
// answer 501, not 500.
func (s *Server) SetFileSystem(agent command.ExecAgent, machines *sandbox.Machines) {
	if agent == nil {
		panic("daemon: SetFileSystem needs an agent")
	}
	if machines == nil {
		panic("daemon: SetFileSystem needs the machine registry")
	}
	s.deps.Fs = agent
	s.deps.Machines = machines
}

// SetGIDPolicy installs the operator's -gid-policy for every sandbox this
// server creates.//
// Without it every create carries the zero policy (GIDRoot), so a binary started
// with -gid-policy=from-uid would still hand the guest a root-group container
// for every SDK-created sandbox, with nothing reporting the mismatch.
//
// It takes kernel.UserGroupPolicy rather than importing internal/domain: the value
// is carried by sandbox.CreateCommand.GIDPolicy, this package already depends on
// app, and a new first-class dependency here is a decision this change is not
// making.
func (s *Server) SetGIDPolicy(policy kernel.UserGroupPolicy) { s.deps.GIDPolicy = policy }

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
func (s *Server) SetDNS(servers []string) {
	if servers == nil {
		s.deps.DNS = nil
		return
	}
	s.deps.DNS = append([]string(nil), servers...)
}

// SetStdinWriter wires the stdin channel and the machine registry, for the same
// reason SetFileSystem exists: the adapter comes from the composition root, and
// until this is called the stdin route answers a typed 501 rather than panicking
// on a nil interface.
func (s *Server) SetStdinWriter(stdin command.StdinWriter, machines *sandbox.Machines) {
	s.deps.SetStdinWriter(stdin, machines)
}

// NewSandboxServerWithCommandRegistry builds a Server over an existing command
// registry instead of minting one inside the constructor. Callers that need a
// registry configured at construction (for example with a stdin contention
// observer) use this entry point.
func NewSandboxServerWithCommandRegistry(
	create *sandbox.CreateSandbox,
	repo *sandbox.Repo,
	images views.ImageMapSource,
	opts ServerOptions,
	commands *command.CommandRegistry,
) *Server {
	if commands == nil {
		panic("daemon: NewSandboxServerWithCommandRegistry needs a command registry")
	}
	s := NewSandboxServer(create, repo, images, opts)
	s.deps.Commands = commands
	return s
}
