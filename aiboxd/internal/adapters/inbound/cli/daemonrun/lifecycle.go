package daemonrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
)

// This file is the DAEMON LIFECYCLE: the backend.Adapters the CLI holds, how the backend
// is opened once the flags are resolved, and how `run`/`daemon` bring a listener
// up and wait for a signal.
//
// It is separate from cli/main.go (the entrypoint) because opening a real backend and
// serving until SIGTERM is a lifetime, not a parse.

// writerOr returns w when it is set, otherwise fallback. It is how a daemon
// print reaches the configured [log] writer, or the process stream when a caller
// invokes the lifecycle directly without one.
func writerOr(w, fallback io.Writer) io.Writer {
	if w != nil {
		return w
	}
	return fallback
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
	// sandbox.GuestSpec.ImageConfig (internal/domain/sandbox/usecase/provision.go:59
	// guestSpec, internal/adapters/outbound/runtime/kata/payload/payload_spec.go:60 containerSpec). One policy, two consumers, so a non-root container cannot
	// be handed a directory it is unable to write.
	//
	// The backend.Adapters are swapped in backend.Open and nowhere else, so this function
	// and the `sandbox` command group reach the same use cases with the same
	// wiring and only the ports' implementations differ.
	a, err := backend.Open(opts.Backend(), opts, gidPolicy, dns, d.hostHard)
	if err != nil {
		return err
	}
	fmt.Fprintln(writerOr(d.logw, os.Stdout), opts.Summarize(d.ids, d.dns, d.authField()))
	// The repo is built FIRST and handed to buildDeps, so Deps.Sandboxes IS this
	// repo: the capacity admission rule reads the same collection the creates
	// below write to. A second Repo would make the count permanently zero.
	repo := sandbox.NewRepo()
	capacity, err := opts.CapacityOf()
	if err != nil {
		return err
	}
	// ONE handle table and ONE lock table, shared by every slice's wiring below.
	// The handle a create records in Deps.Machines is what the exec and stop paths
	// resolve, so a second table is a daemon that creates fine and then answers
	// "machine not found" to every later verb. This is the same argument as repo:
	// the shared state is built once, here, and handed down.
	machines := sandbox.NewMachines()
	locks := sandbox.NewLocks()
	deps := backend.BuildDeps(a, opts.Backend(), repo, capacity, machines, locks)
	cmdDeps := backend.BuildCommandDeps(a, opts.Backend(), repo, capacity, machines, locks)
	snapDeps := backend.BuildSnapshotDeps(a, opts.Backend(), repo, capacity, machines, locks)

	// The create is wired through the SNAPSHOT slice, not sandbox directly: the
	// create-from-snapshot seam lives there (it owns the registry and the store),
	// and a create wired without it answers "this backend serves no snapshots"
	// for every source=... request.
	create := snapshot.NewCreateSandbox(snapDeps)
	stop := sandbox.NewStopSandbox(deps, repo)
	// The ended-session catalogue is created before the restore so the history
	// the previous process persisted is loaded into it, and handed to ServeHTTP
	// which attaches it to the repo with this process's view store.
	sessions := session.NewCatalogue()

	// The artifact tree every create, stop and resume writes to is swept before
	// anything creates: a prior process that died between Writable and Provision
	// left a directory no sandbox names, and nothing later would ever reclaim it.
	// On the real backend the persisted records are restored FIRST, so the live
	// sets are what this process can still address; a corrupt manifest is a
	// startup failure rather than a sweep on a partial view. The fake backend
	// stays ephemeral. A sweep failure is logged, never fatal.
	sweepStore, _ := deps.Artifacts.(backend.SweepRecorder)
	if err := RestoreAndSweep(ctx, opts, repo, snapDeps.Registry, sessions, sweepStore, func(f string, a ...any) {
		fmt.Fprintf(writerOr(d.logw, os.Stderr), f+"\n", a...)
	}); err != nil {
		return err
	}

	// -http serves the API and nothing else: the demo below creates, execs and
	// stops a sandbox, and doing that on the same repo would make the API's
	// lists depend on whether the demo ran. A served process is a control
	// plane; the demo stays the CLI it has always been.
	if httpAddr != "" {
		return ServeHTTP(ctx, ServeConfig{
			Addr:        httpAddr,
			Create:      create,
			Run:         cmdp.NewRunCommand(cmdDeps, repo),
			Stop:        stop,
			Repo:        repo,
			Images:      images,
			Deps:        deps,
			CmdDeps:     cmdDeps,
			SnapDeps:    snapDeps,
			Sessions:    sessions,
			BackendName: opts.Backend(),
			GIDPolicy:   gidPolicy,
			AuthToken:   authToken,
			ChrootBase:  opts.ChrootBase(),
			DNS:         dns,
			Reload: ReloadConfig{
				Signals:    d.reloadSignals,
				ConfigPath: d.configPath,
				Startup:    opts,
				HostHard:   d.hostHard,
				Logw:       d.logw,
			},
			Logw: d.logw,
		})
	}

	// No -http is the DEMO, and it is the same four verbs a person would type:
	// create, exec, stop, stop again. It used to be an inline create/exec/stop
	// block in this function, so the invariants it demonstrates (a second stop is
	// idempotent, an exec after stop is a typed refusal) were proved by a path
	// only the demo took. Routing it through the verb table means `make
	// conformance`'s demo and a hand-typed `aiboxd sandbox create` cannot diverge.
	rec := a.CallLog()
	demoWiring := &sandboxverbs.DemoWiring{CmdDeps: &cmdDeps, Stop: stop.StopSandbox}
	return runSandboxDemo(ctx, rec, opts, deps, repo, demoWiring,
		backend.RunCreateCommand(image, memMiB, vcpus, gidPolicy, dns), execLine, d.logw)
}

// runSandboxDemo is `aiboxd run` with no -http: the four verbs, in order, on the
// wiring runDaemon already built.
//
// It is the demo the daemon has always printed (create, exec, stop, stop again,
// and a refused exec), but it no longer carries its own copy of the use cases:
// each step calls the SAME verb body the `sandbox` group dispatches, through the
// Demo* seams that package exports. The two cannot diverge because there is one
// implementation.
//
// opts is the DAEMON'S OWN parsed options, not a reconstruction: the group's
// settings (-backend, -gid-policy, -dns) are the ones the daemon resolved, and a
// second copy would be a different configuration wearing the same name.
func runSandboxDemo(ctx context.Context, calls wiring.CallLog, opts *options.Options, deps sandbox.Deps, repo *sandbox.Repo,
	demoWiring *sandboxverbs.DemoWiring, cmd sandbox.CreateCommand, execLine string, w io.Writer) error {
	out := writerOr(w, os.Stdout)
	errw := writerOr(w, os.Stderr)
	execArgv, err := options.SplitExecLine(execLine)
	if err != nil {
		return fmt.Errorf("-exec: %w", err)
	}
	// create: the same body `aiboxd sandbox create` runs. The command's DNS and
	// GIDPolicy are carried exactly as the daemon resolved them, and its
	// confirmation is discarded — the `created ...` line below is this function's.
	code, sb, err := sandboxverbs.DemoCreate(ctx, opts, deps, repo, cmd)
	if err != nil {
		return err
	}
	if code != options.ExitOK {
		return fmt.Errorf("create exited %d", code)
	}

	att := sb.Attachment()
	fmt.Fprintf(out, "created %s from %v (%v, %v): state=%v machine=%d net=%s tap=%s guest=%s/%d\n",
		sb.ID(), sb.Image(), sb.MemoryMiB(), sb.VCPUs(), sb.State(),
		sb.MachineRef(), att.NetworkID(), att.TAP(), att.IP(), att.PrefixLen())
	if calls != nil {
		fmt.Fprintf(out, "boot order: %s\n", strings.Join(calls.Calls(), " -> "))
	} else {
		fmt.Fprintln(out, "boot order: ")
	}

	// exec: the verb's body, so the guest's streams go to the CLI's and the
	// exit code is the guest's.
	code, err = sandboxverbs.DemoExec(ctx, opts, deps, repo, demoWiring, sb.ID(), execArgv, out, errw)
	if err != nil {
		return err
	}
	if code != options.ExitOK {
		return fmt.Errorf("exec exited %d", code)
	}
	fmt.Fprintf(out, "exec %q: exit=%d\n", execLine, code)

	// stop, twice: the second proves idempotence, which is the contract. The
	// verb's own `stopped ...` line is kept for the first and discarded for the
	// second, so the demo reads as it always has while both go through the verb.
	if _, err := sandboxverbs.DemoStop(ctx, opts, deps, repo, demoWiring, sb.ID(), out, errw); err != nil {
		return err
	}
	if _, err := sandboxverbs.DemoStop(ctx, opts, deps, repo, demoWiring, sb.ID(), io.Discard, io.Discard); err != nil {
		return err
	}
	fmt.Fprintln(out, "second stop: nil (idempotent)")

	// A refused exec after stop must be a typed error, not a panic or a silent
	// success.
	if _, err := sandboxverbs.DemoExec(ctx, opts, deps, repo, demoWiring, sb.ID(), []string{"/bin/true"}, io.Discard, io.Discard); err != nil {
		if !errors.Is(err, sandbox.ErrNotReady) && !errors.Is(err, sandbox.ErrSandboxStopped) && !errors.Is(err, sandbox.ErrSandboxNotResumable) {
			return err
		}
		fmt.Fprintf(out, "exec after stop: refused (%v)\n", err)
	} else {
		return errors.New("exec after stop succeeded, want a refusal")
	}
	return nil
}
