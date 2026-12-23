package daemonrun

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/outbound/host"
	"aiboxd/internal/shared/kernel"
)

// This file is the daemon's STARTUP DECISION: validate the backend, prove the
// assets, resolve the token, the uid pair, the resolvers and the image map, all
// before anything is constructed or a socket exists.
//
// It is separate from the dispatch table because this is the one body that must
// not half-run: a refusal here has to leave no daemon and no bound port behind,
// and that property is what the order exists for.

// `serve` was removed rather than shipped: it was documented as "exit 0 once the
// listener is bound", and nothing implemented that — the flag was ignored, so it
// behaved as `run` and its help page lied. `make conformance` polls the port
// instead, which is one loop with an obvious meaning and no second startup path.
//
// The order is load-bearing and unchanged from the pre-split binary: validate the
// backend, prove the assets, resolve the token, resolve the uid pair, resolve the
// resolvers, load the image map — ALL before anything is constructed or a socket
// exists. A refusal therefore cannot leave a half-wired daemon or a bound port
// behind, and a missing -kernel fails naming the flag rather than at the first boot
// inside the jailer, where the path is chroot-relative.
func daemonMain(opts *options.Options, root options.RootConfig, stderr io.Writer) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	var hostHard uint64
	if opts.Backend() == options.BackendReal {
		if err := opts.RealAssets(); err != nil {
			return err
		}
		// -netns-dir is NOT an asset (see RealAssets): it is created here, at the
		// same startup gate, when it is absent and this process may create it,
		// and refused with the remedy named when it may not. Doing it here rather
		// than in the network adapter keeps a creatable host prerequisite out of
		// a constructor whose contract is that it probes nothing.
		if err := options.EnsureNetNSDir(opts.NetNSDir(), os.Mkdir); err != nil {
			return err
		}
		// THE HOST PREFLIGHT. Real backend only: the fake doubles need nothing from
		// the machine. An uncapped daemon (capacity 0) reads no capacity facts and
		// refuses nothing on capacity, but preflight still requires -cache-dir and
		// checks whether that directory can support reflink (a clone that cannot
		// reflink falls back to a full copy; the probe is advisory, not a refusal).
		//
		// The hard descriptor limit is read ONCE here and used for both decisions
		// below: the preflight's requirement and the jailer's derived budget. Two
		// reads could observe different limits and the two answers would disagree.
		hard, err := host.NoFileHardLimit()
		if err != nil {
			return fmt.Errorf("read RLIMIT_NOFILE: %w", err)
		}
		hostHard = hard
		capacity, err := opts.CapacityOf()
		if err != nil {
			return err
		}
		if capacity.Configured() {
			if err := options.CheckJailerNoFile(
				options.JailerNoFile(uint64(opts.VMMNoFile()), uint64(opts.VMMNoFileCeiling()), hard),
				hard, "-vmm-no-file", "-vmm-no-file-ceiling"); err != nil {
				return err
			}
		}
		advisories, err := backend.Preflight(backend.PreflightOptions{
			Backend:     opts.Backend(),
			Capacity:    uint64(capacity),
			MemMiBPerVM: uint64(opts.MemMiB()),
			CacheDir:    opts.CacheDir(),
			KernelPath:  opts.KernelPath(),
			Host: host.Host{
				NoFileHard:          func() (uint64, error) { return hard, nil },
				MemAvailableMiB:     host.MemAvailableMiB,
				NeighbourThresholds: host.System().NeighbourThresholds,
			},
			ReflinkProbe: host.ProbeReflink,
		})
		if err != nil {
			return err
		}
		for _, a := range advisories {
			fmt.Fprintf(stderr, "aiboxd: advisory: %s\n", a.Message)
		}
	}

	policy, err := opts.ResolveGIDPolicy()
	if err != nil {
		return err
	}

	// The token is resolved only when the API is served: `run` with no -http is
	// the CLI demo, binds no socket, and has nothing to authenticate — and
	// generating a credential for it would mint a secret no listener uses.
	//
	// With no token from flag, environment or config file, startupToken CREATES
	// one (tokenfile.go) and the startup line below names the FILE. The value is
	// never printed by any command.
	var authToken, authLine string
	if opts.HTTPAddr() != "" {
		token, src, err := opts.ResolveStartupToken()
		if err != nil {
			return err
		}
		authToken = token
		authLine = opts.AuthSummary(token, src)
	}

	ids := opts.NewVMIDs()

	dns, err := opts.DNSServerList(options.DefaultResolvConfPath(), options.SystemdResolvedUpstreamPath())
	if err != nil {
		return err
	}

	images, err := daemon.LoadImageMap(opts.ImageMap())
	if err != nil {
		return err
	}

	// The startup report's sink: the configured [log] file if there is one,
	// otherwise the inherited stderr. This is the whole of what a deployment gets
	// instead of `>log 2>&1`, and it is why the unit file needs no shell.
	logw, closeLog, err := options.OpenLog(root.LogFile(), stderr)
	if err != nil {
		return err
	}
	defer closeLog()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// SIGHUP is a RELOAD, never a shutdown: caught here so the default action
	// (terminate) cannot happen, and handed to ServeHTTP's loop.
	sighup := make(chan os.Signal, 1)
	signal.Notify(sighup, syscall.SIGHUP)
	defer signal.Stop(sighup)

	return runDaemon(ctx, daemonRun{
		configPath:    root.ConfigPath(),
		reloadSignals: sighup,
		image:         opts.Image(),
		memMiB:        opts.MemMiB(),
		vcpus:         opts.VCPUs(),
		execLine:      opts.ExecLin(),
		policy:        policy,
		httpAddr:      opts.HTTPAddr(),
		images:        images,
		opts:          opts,
		ids:           ids,
		authToken:     authToken,
		authLine:      authLine,
		dns:           dns,
		hostHard:      hostHard,
		logw:          logw,
	})
}

// daemonRun is the resolved, validated bundle `runDaemon` needs. A struct rather
// than eleven positional parameters: two of the parameters were adjacent strings
// (chrootBase, authToken) and a transposition there would have been a compile-clean
// disaster.
type daemonRun struct {
	image    string
	execLine string
	memMiB   int
	vcpus    int
	policy   kernel.UserGroupPolicy
	httpAddr string
	images   daemon.ImageMapSource
	opts     *options.Options
	ids      options.VMIDs
	// authToken is the credential itself; authLine is what the startup report
	// says ABOUT it (its source, never its value). They are separate fields
	// because the one that is safe to log is a different thing from the one that
	// authenticates, and an accidental swap must not be spelled the same way.
	authToken string
	authLine  string
	dns       []string
	hostHard  uint64
	logw      io.Writer
	// configPath is the resolved -config file, re-read on SIGHUP; empty means
	// no file to reload.
	configPath    string
	reloadSignals <-chan os.Signal
}

// authField is the auth part of the startup line, falling back to the bare
// "on" marker when no token was resolved (the CLI demo path, which serves no
// API).
func (d daemonRun) authField() string {
	if d.authLine != "" {
		return d.authLine
	}
	return options.AuthEnabledSummary
}
