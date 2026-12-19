// Command aiboxd is a runnable demonstration of the hexagonal service: the
// application layer wired against the in-memory fakes, so it runs on any host
// with no root, no Firecracker and no network.
//
// It is a harness, not a control plane: the fakes model no kernel behaviour.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/adapters/httpapi"
	"aiboxd/internal/app"
	"aiboxd/internal/domain"
	"aiboxd/internal/host"
	"aiboxd/internal/ports"
)

func main() {
	os.Exit(cliMain(os.Args[1:], os.Stdout, os.Stderr))
}

// gidPolicyEnv is the environment variable consulted when -gid-policy was not
// passed explicitly. A flag wins over it; an unset variable is not an error,
// because an empty value parses to DefaultUserGroupPolicy.
const gidPolicyEnv = "AIBOXD_GID_POLICY"

// adapters are the ports one backend wires, before they are assembled into
// app.Deps.
//
// THE SWITCH LIVES HERE AND NOWHERE ELSE. It used to be inline in runDaemon, which
// meant a second consumer of the backend choice (the `sandbox` command group) had
// to copy it — and a copied switch is two places for the fake path to gain a real
// adapter or for the real path to lose one. Both consumers call
// openBackend; neither re-selects.
type adapters struct {
	runtime ports.Runtime
	network ports.Network
	store   ports.ArtifactStore
	agent   ports.Agent
	// snapshots is the explicit-snapshot disk store. It is a SECOND port on the
	// same artifact tree (the real store implements both), constructed here rather
	// than derived in buildDeps: a Deps field that could be nil would make the
	// composition root's validation the only thing standing between a request and
	// a nil dereference, and the fake path needs its own double.
	snapshots ports.SnapshotStore
	// streamAgent is the same real agent under its OTHER port, nil for the fake.
	// The stream is always selected by selectStream from the BACKEND, never from
	// this field's presence: a fake backend handed a real agent still gets the
	// scripted double.
	streamAgent ports.ExecStreamer
}

// hostNoFileHard is this process's hard RLIMIT_NOFILE, as a seam: a test
// substitutes it so the real path's derivation is assertable on any runner.
//
// It is read HERE, on the real-backend path only. -backend=fake never consults it,
// which is what keeps the fake path free of host facts.
var hostNoFileHard = func() uint64 {
	h, err := hostHardNoFile()
	if err != nil {
		return 0
	}
	return h
}

// hostHardNoFile is the real read, in its own function so the seam above can stay
// a plain no-argument replacement.
func hostHardNoFile() (uint64, error) {
	return host.NoFileHardLimit()
}

// openBackend constructs the adapters for backend.
//
// The fake path needs no root, no Firecracker and no network; it is the default
// because that is what `make conformance` and the sandbox verbs run against. The
// real path constructs the three host adapters and the guest agent, and reports
// every failure as errRealBackendUnavailable so a caller can tell "this host
// cannot run the real backend" from "the request was wrong".
//
// opts is the daemon's flag bundle, which carries every path the real adapters
// need. A caller that is not the daemon (the sandbox command group) passes the
// options its own configuration resolved, so the paths still come from the same
// flags and the same defaults.
func openBackend(backend string, opts *options, policy domain.UserGroupPolicy, dns []string) (adapters, error) {
	if backend != backendReal {
		rec := fake.NewRecorder()
		return adapters{
			runtime:   fake.NewRuntime(rec),
			network:   fake.NewNetwork(rec),
			store:     fake.NewArtifactStore(rec),
			agent:     fake.NewAgent(rec),
			snapshots: fake.NewSnapshotStore(rec),
		}, nil
	}

	ids := opts.newVMIDs()
	// The artifact store resolves the default working directory's owner with the
	// SAME policy the container's process user is resolved under (see
	// artifactsConfig), so the directory owner and the process user cannot drift.
	store, err := artifactsNew(artifactsConfig(opts, policy, dns))
	if err != nil {
		return adapters{}, fmt.Errorf("%w: %w", errRealBackendUnavailable, err)
	}
	fc, err := firecrackerNew(opts.firecrackerConfig(ids, hostNoFileHard()))
	if err != nil {
		return adapters{}, fmt.Errorf("%w: %w", errRealBackendUnavailable, err)
	}
	net, err := buildNetwork(opts.networkConfig(ids))
	if err != nil {
		return adapters{}, fmt.Errorf("%w: %w", errRealBackendUnavailable, err)
	}
	// The packaged guest agent. It shares the vsock the runtime's config exposes
	// and is handed the ImageConfig hop that closes -gid-policy.
	kataAgent := kataNewAgent(0)
	return adapters{
		runtime: fc,
		network: net,
		store:   store,
		agent:   kataAgent,
		// The same *artifacts.Store implements ports.SnapshotStore: an explicit
		// snapshot is the same reflink into the same tree, under snapshots/<id>.
		snapshots: store,
		// The same object serves the streaming port: kata.Agent implements
		// ports.ExecStreamer (kata/stream.go:15), so one dialler and one exec
		// counter cover both paths.
		streamAgent: kataAgent,
	}, nil
}

// runDaemon is the daemon body: wiring, then either the HTTP API or the CLI demo.
//
// It is reached from daemonMain (cli.go), which has already validated the backend,
// proved the assets, resolved the token, the uid pair, the resolvers and the image
// map. Everything here is therefore already known-good, and a failure returned from
// it is a WIRING failure — a missing binary the asset check could not see, or a
// listener that a second process took.
func runDaemon(ctx context.Context, d daemonRun) error {
	opts := d.opts
	gidPolicy := d.policy
	image := d.image
	memMiB, vcpus := d.memMiB, d.vcpus
	execLine := d.execLine
	httpAddr := d.httpAddr
	images := d.images
	authToken := d.authToken
	dns := d.dns
	// gidPolicy was already parsed before this runs, so a bad value failed
	// startup instead of being defaulted here. It is now APPLIED, on both sides
	// of the same decision: the artifact store is built with it (so the default
	// working directory inside every artifact is owned by the image's user
	// under this policy), and the container spec resolves the process gid from
	// it once the image config reaches the agent through
	// ports.GuestSpec.ImageConfig (app/create.go, kata/payloads.go
	// containerSpec). One policy, two consumers, so a non-root container cannot
	// be handed a directory it is unable to write.
	//
	// The adapters are swapped in openBackend and nowhere else, so this function
	// and the `sandbox` command group reach the same use cases with the same
	// wiring and only the ports' implementations differ.
	a, err := openBackend(opts.backend, opts, gidPolicy, dns)
	if err != nil {
		return err
	}
	// The repo is built FIRST and handed to buildDeps, so Deps.Sandboxes IS this
	// repo: the capacity admission rule reads the same collection the creates
	// below write to. A second Repo would make the count permanently zero.
	repo := app.NewRepo()
	capacity, err := opts.capacityOf()
	if err != nil {
		return err
	}
	deps := buildDeps(a, opts.backend, repo, capacity)

	create := app.NewCreateSandbox(deps)
	stop := app.NewStopSandbox(deps, repo)

	// The artifact tree every create, stop and resume writes to is swept before
	// anything creates: a prior process that died between Writable and Provision
	// left a directory no sandbox names, and nothing later would ever reclaim it.
	// The live sets are what THIS process holds (empty at start) and what it can
	// restore — at startup, nothing, so every entry no longer named is transient.
	// It runs on both backends (the fake records the call so conformance covers
	// it) and a failure is logged, never fatal.
	sweepStore, _ := deps.Artifacts.(sweepRecorder)
	if err := startupArtifactSweep(ctx, sweepStore, repo.IDs(), nil, func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, f+"\n", a...)
	}); err != nil {
		return err
	}

	// -http serves the API and nothing else: the demo below creates, execs and
	// stops a sandbox, and doing that on the same repo would make the API's
	// lists depend on whether the demo ran. A served process is a control
	// plane; the demo stays the CLI it has always been.
	if httpAddr != "" {
		return serveHTTP(ctx, httpAddr, create, app.NewRunCommand(deps, repo), stop, repo, images, deps, opts.backend, gidPolicy, authToken, opts.chrootBase, dns)
	}

	// No -http is the DEMO, and it is the same four verbs a person would type:
	// create, exec, stop, stop again. It used to be an inline create/exec/stop
	// block in this function, so the invariants it demonstrates (a second stop is
	// idempotent, an exec after stop is a typed refusal) were proved by a path
	// only the demo took. Routing it through the verb table means `make
	// conformance`'s demo and a hand-typed `aiboxd sandbox create` cannot diverge.
	rec := a.recorder()
	return runSandboxDemo(ctx, rec, opts, deps, repo,
		runCreateCommand(image, memMiB, vcpus, gidPolicy, dns), execLine)
}

// runSandboxDemo is `aiboxd run` with no -http: the four verbs, in order, on the
// wiring runDaemon already built.
//
// It is the demo the daemon has always printed (create, exec, stop, stop again,
// and a refused exec), but it no longer carries its own copy of the use cases:
// each step calls the SAME verb body the `sandbox` group dispatches, through a
// sandboxInvocation built from the wiring it was handed. The two cannot diverge
// because there is one implementation.
//
// opts is the DAEMON'S OWN parsed options, not a reconstruction: the group's
// settings (-backend, -gid-policy, -dns) are the ones the daemon resolved, and a
// second copy would be a different configuration wearing the same name.
func runSandboxDemo(ctx context.Context, rec *fake.Recorder, opts *options, deps app.Deps, repo *app.Repo,
	cmd app.CreateCommand, execLine string) error {
	depsCopy := deps
	inv := &sandboxInvocation{
		opts: opts,
		deps: &depsCopy,
		repo: repo,
		// The demo prints its own `created ...` line below, so the verb's
		// confirmation is discarded here rather than printed twice — both the id on
		// stdout and the `created ...` sentence on stderr, which is the pair the
		// create verb now emits. Everything else about the body is unchanged: this
		// is the same call the group's `create` makes.
		stdout:  io.Discard,
		stderr:  io.Discard,
		painter: painterForStdout(os.Stdout),
		create: &sandboxCreateOptions{
			image:  cmd.Image,
			memory: cmd.MemoryMiB,
			vcpus:  cmd.VCPUs,
		},
	}

	// create: the same body `aiboxd sandbox create` runs. The command's DNS and
	// GIDPolicy are carried exactly as the daemon resolved them.
	code, sb, err := runSandboxCreateWith(ctx, inv, cmd)
	if err != nil {
		return err
	}
	if code != exitOK {
		return fmt.Errorf("create exited %d", code)
	}
	// The create's own confirmation was discarded; from here the verbs print for
	// real.
	inv.stderr = os.Stderr

	att := sb.Attachment()
	fmt.Printf("created %s from %v (%v, %v): state=%v machine=%d net=%s tap=%s guest=%s/%d\n",
		sb.ID(), sb.Image(), sb.MemoryMiB(), sb.VCPUs(), sb.State(),
		sb.MachineRef(), att.NetworkID, att.TAP, att.IP, att.PrefixLen)
	fmt.Printf("boot order: %s\n", strings.Join(rec.Calls(), " -> "))

	// From here on the verbs print for real: exec streams the guest's output to
	// this process's own streams, and stop reports the state it reached.
	inv.stdout = os.Stdout

	// exec: the verb's body, so the guest's streams go to the CLI's and the
	// exit code is the guest's.
	inv.args = append([]string{sb.ID(), "--"}, strings.Fields(execLine)...)
	code, err = runSandboxExec(ctx, inv)
	if err != nil {
		return err
	}
	if code != exitOK {
		return fmt.Errorf("exec exited %d", code)
	}
	fmt.Printf("exec %q: exit=%d\n", execLine, code)

	// stop, twice: the second proves idempotence, which is the contract. The
	// verb's own `stopped ...` line is kept for the first and discarded for the
	// second, so the demo reads as it always has while both go through the verb.
	inv.args = []string{sb.ID()}
	if _, err := runSandboxStop(ctx, inv); err != nil {
		return err
	}
	inv.stdout = io.Discard
	if _, err := runSandboxStop(ctx, inv); err != nil {
		return err
	}
	fmt.Println("second stop: nil (idempotent)")

	// A refused exec after stop must be a typed error, not a panic or a silent
	// success.
	inv.args = []string{sb.ID(), "--", "/bin/true"}
	if _, err := runSandboxExec(ctx, inv); err != nil {
		if !errors.Is(err, domain.ErrNotReady) {
			return err
		}
		fmt.Printf("exec after stop: refused (%v)\n", err)
	} else {
		return errors.New("exec after stop succeeded, want a refusal")
	}
	return nil
}

// runCreateCommand builds the command for RUN's one sandbox, which is the demo
// path (no -http).
//
// It is a separate function from createCommand so run's call site is testable
// on its own: run() cannot be invoked from a test (it serves until a signal, or
// runs a demo that needs a boot), and a test that only exercised createCommand
// would pass while run() went back to an inline literal — which is exactly the
// seam where -gid-policy was being dropped. The two are deliberately the same
// body; the split exists for the call site, not for the content.
func runCreateCommand(image string, memMiB, vcpus int, gidPolicy domain.UserGroupPolicy, dns []string) app.CreateCommand {
	return createCommand(image, memMiB, vcpus, gidPolicy, dns)
}

// createCommand builds the app.CreateCommand for one sandbox, as the BINARY
// builds it: it takes the parsed policy and the resolved resolver list and
// passes them through.
//
// Run uses it through runCreateCommand. The HTTP path builds its own command in
// handlers_sandbox.go, which is why the same policy is also installed on the
// server there (Server.SetGIDPolicy) and why the resolvers are installed there
// too (Server.SetDNS). Both are values threaded from here, never re-derived per
// request: a sandbox's resolver must not depend on when it was created.
//
// A caller with no policy gets the zero value (GIDRoot), the documented
// default, so omitting the field is not silently equivalent to from-uid. DNS has
// NO default: an empty list is refused by the use case, because a sandbox with
// no resolver is the failure this whole path exists to prevent.
func createCommand(image string, memMiB, vcpus int, gidPolicy domain.UserGroupPolicy, dns []string) app.CreateCommand {
	return app.CreateCommand{
		Image:     image,
		MemoryMiB: memMiB,
		VCPUs:     vcpus,
		GIDPolicy: gidPolicy,
		DNS:       dns,
	}
}

// buildDeps assembles the wired Deps for the chosen backend.
//
// It is a function rather than a literal inside run so the WIRING can be
// asserted without serving or creating anything: a mutation that selects the
// right streamer and then overwrites Deps.Stream with the fake would pass every
// selectStream test, and that is precisely the bug this change exists to fix.
//
// The two backends get DIFFERENT Stream values, and that is the point. The fake
// gets a scripted double: one running command that writes "hello\n" and exits 0,
// then a second that writes nothing and exits 7. It does not read the command
// string — it does not know `echo` from `sh -c 'exit 7'` — it just hands out the
// next step, which is enough for the conformance driver to observe both a zero
// and a non-zero exit through the real SDK. Anything the driver runs past the
// second step repeats the last one (7).
//
// The real backend gets the kata agent, because a guest command must report the
// GUEST's output and exit code (see selectStream). Stream is the incremental
// sibling of Agent: the command route reads output as it arrives, which Exec
// cannot do because it returns one []byte at exit.
//
// sandboxes is the repo THIS wiring's use cases write to, and it is a parameter
// rather than something buildDeps constructs so the two cannot diverge: the
// admission limit is counted from the same map the creates mutate, and a second
// Repo would report zero live sandboxes forever and silently defeat
// -max-sandboxes. Every caller therefore creates the repo first.
//
// capacity is the operator's -max-sandboxes as already parsed. It is a PARAMETER for
// the same reason: the daemon and the `sandbox` group must enforce the number from
// the ONE options struct they parsed, not a second read of the flag that could
// disagree with the report.
func buildDeps(a adapters, backend string, sandboxes ports.SandboxCounter, capacity domain.MaxSandboxes) app.Deps {
	return app.Deps{
		Runtime:   a.runtime,
		Network:   a.network,
		Agent:     a.agent,
		Artifacts: a.store,
		IDs:       fake.NewIDs(),
		Stream:    selectStream(backend, a.recorder(), a.streamAgent),
		Machines:  app.NewMachines(),
		Locks:     app.NewLocks(),
		// The snapshot store and its registry are per WIRING, not per request: the
		// registry is the in-process record of which snapshots exist, and a use
		// case that minted its own would not see what the snapshot service stored.
		// The store comes from the adapter set (the real artifact store, or the
		// fake's double), so the two backends differ in the tree behind it and
		// nowhere else.
		Snapshots: a.snapshots,
		Registry:  app.NewSnapshotRegistry(),
		Sandboxes: sandboxes,
		Capacity:  capacity,
	}
}

// recorder is the shared fake recorder, or nil for a backend that has no fakes.
//
// It is read off the RUNTIME rather than carried beside it, so there is one
// recorder per fake backend by construction: the network, artifact and agent
// doubles a fake adapter set is built with all append to the runtime's. A nil
// result is what selectStream expects for the real backend, where no fake exists
// and the scripted streamer is never selected.
func (a adapters) recorder() *fake.Recorder {
	if rt, ok := a.runtime.(*fake.Runtime); ok {
		return rt.Rec
	}
	return nil
}

// serveHTTP runs the Vercel-compatible API until ctx is cancelled.
//
// The listener is bound BEFORE serving, so a port already in use fails startup
// with the address rather than being discovered by the first client, and the
// address actually bound is what gets logged (":0" is a legitimate request and
// only the listener knows what it became).
//
// Shutdown waits for in-flight requests: a create that is halfway through
// materialising an image is a real VM on a real host, and abandoning it on
// Ctrl-C would leak it. The timeout is the backstop for a wedged request.
func serveHTTP(ctx context.Context, addr string, create *app.CreateSandbox, run *app.RunCommand, stop *app.StopSandbox, repo *app.Repo, images httpapi.ImageMapSource, deps app.Deps, backend string, gidPolicy domain.UserGroupPolicy, authToken, chrootBase string, dns []string) error {
	// The token is checked HERE, before the server is built and before
	// net.Listen, not inside the handler. main already refused to get this far
	// without one; the repeat is because serveHTTP is a seam a test (or a
	// future caller) can reach directly, and the window it closes is a real one:
	// a server that bound first and discovered its missing credential later
	// would be reachable for as long as the check took.
	//
	// An empty token is refused here rather than left to SetAuthToken's panic:
	// a startup failure is an error with a message, not a stack trace.
	if strings.TrimSpace(authToken) == "" {
		return fmt.Errorf("-auth-token is required (or set %s): this API creates and "+
			"drives sandboxes as root, so the daemon will not start without a shared bearer "+
			"token", authTokenEnv)
	}

	srv := httpapi.NewSandboxServer(create, repo, images, httpapi.ServerOptions{AuthToken: authToken})
	srv.SetCommandRunner(run)
	srv.SetStopRunner(stop)
	// The resume use case is built from the same Deps and repo as create, stop
	// and run: it is constructed HERE rather than passed in so serveHTTP's
	// signature stays the one the tests and runDaemon already depend on. It is
	// wired, not optional: GET ?resume=true is how a client answers the 410
	// sandbox_stopped the session routes emit, and an unwired server would answer
	// that 410 forever.
	srv.SetResumeRunner(app.NewResumeSandbox(deps, repo))
	// The explicit-snapshot service is wired from the same Deps and repo, and
	// for the same reason: the four snapshot routes are the surface an SDK
	// client takes to capture a session and then boot a new sandbox from it, and
	// an unwired server would answer every one of them 501 while the use cases
	// underneath were perfectly capable.
	srv.SetSnapshots(app.NewSnapshotService(deps, repo))
	// The -gid-policy the process was started with reaches every sandbox created
	// through the API. This is the path `make conformance` and every SDK client
	// take, so without it the flag would be observable only in run()'s demo and
	// the setting would be inert where it actually matters.
	srv.SetGIDPolicy(gidPolicy)
	// The resolved guest resolvers reach every sandbox created through the API
	// for the same reason: this is the path `make conformance` and every SDK
	// client take, so without it -dns would be observable only in run()'s demo
	// and the setting would be inert exactly where it matters. There is no
	// default filled in here: an empty list is refused by the use case before
	// anything boots.
	srv.SetDNS(dns)
	// fs/write, fs/read and fs/mkdir all run their commands on the agent
	// channel inside the container. The real backend wires it; the fake leaves it
	// unset so all three routes answer a typed 501 instead of reporting bytes and
	// directories that do not exist. fs/write used to be wired separately, to a
	// CopyFile writer whose bytes no container could see.
	if a := fileSystem(backend, deps.Agent); a != nil {
		srv.SetFileSystem(a, deps.Machines)
	}
	// The stdin route writes into a command started earlier, so it needs the
	// guest channel and the machine registry — same rule again: the real backend
	// wires it, the fake leaves it unset and the route answers a typed 501
	// instead of reporting bytesWritten for a pipe that does not exist.
	if w := stdinWriter(backend, deps.Agent); w != nil {
		srv.SetStdinWriter(w, deps.Machines)
	}

	// The chroot base is claimed BEFORE a listener exists, for the same reason
	// the token is checked above: a daemon that does not own its jail base must
	// not be reachable. The lock is held for the process lifetime — closing the
	// file releases it — and a second daemon fails here with the path named.
	//
	// The sweep runs under that lock, on the real backend only. Its errors are
	// logged, never returned: a jail the sweep could not tidy must not stop the
	// control plane. A LOCK error is returned: two owners of one chroot base
	// would sweep each other's live jails.
	sweeper, _ := deps.Runtime.(orphanSweeper)
	// The netns reconcile is the sibling assertion, for the same reason: the
	// fake network adapter has no namespaces, so the concept stays out of the
	// port. Sandbox ids restart at sb-1 every process while <NetNSDir> survives,
	// so without this the first post-restart create collides EEXIST with the
	// previous daemon's handle.
	netnsRec, _ := deps.Network.(netnsReconciler)
	lock, lerr := startupSweepLogged(ctx, backend, chrootBase, sweeper, func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, f+"\n", a...)
	}, netnsRec)
	if lerr != nil {
		return lerr
	}
	if lock != nil {
		// Deliberately never closed while serving: the flock IS the ownership
		// claim, and closing it would let a second daemon in.
		defer lock.Close()
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	server := &http.Server{
		Handler: srv,
		// A read timeout bounds a client that opens a connection and stalls
		// mid-body: without it a single socket holds a connection and a
		// goroutine forever. There is no WriteTimeout at all, deliberately: a
		// command response stays open for the length of a guest command, and a
		// write deadline would truncate it mid-stream — which the client would
		// then have to recover from via the logs replay.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		fmt.Printf("serving the Vercel-compatible API on http://%s (image map: %s)\n", ln.Addr(), images.Source)
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down the HTTP server: %w", err)
	}
	fmt.Println("HTTP server stopped")
	return nil
}

// newScriptedStreamer returns the fake streamer the binary serves with, primed
// with a fixed two-step SCRIPT.
//
// It is a scripted double, NOT a shell. The fake never looks at the command it
// is handed: it pops the next step and reports what that step says. Two steps
// are enough for the conformance driver to observe a zero exit and a non-zero
// one through the real SDK, which is exactly why the script exists — a single
// constant exit code (the old wiring) reports exitCode=0 for a command that
// should fail. The steps:
//
//  1. stdout "hello\n", exit 0   (the driver's `echo hello`)
//  2. stdout "",       exit 7    (the driver's `sh -c 'exit 7'`)
//
// A third Start repeats the last step, so a driver that runs more commands than
// are scripted still terminates with a non-zero code rather than hanging.
//
// The step content is NOT keyed by command name on purpose. A name-keyed map
// would need an entry for every command a driver might send and would silently
// fall back to some default for the rest; a queue is deterministic for the
// sequential driver this binary is proven against, and it teaches the fake
// nothing about shell syntax.
func newScriptedStreamer(rec *fake.Recorder) *fake.Streamer {
	s := fake.NewStreamer(rec)
	s.SetScript([]fake.Step{
		{Stdout: []byte("hello\n"), ExitCode: 0},
		{ExitCode: 7},
	})
	return s
}
