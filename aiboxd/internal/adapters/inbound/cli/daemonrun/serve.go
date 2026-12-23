package daemonrun

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"
)

// This file is the HTTP serving path: serveHTTP and the listener it owns until the
// context is cancelled.
//
// It is separate from the lifecycle because the listener is the one thing an
// operator can observe from outside, and its shutdown is what makes `status`
// meaningful.

// snapshotReapInterval is how often the daemon reclaims the disk behind expired
// snapshots. A ticker is what the running process needs; the startup artifact
// sweep already handles a restart.
const snapshotReapInterval = time.Minute

// defaultShutdownTimeout is how long ServeHTTP waits for in-flight requests and
// detached command streams to drain before reporting a timeout.
const defaultShutdownTimeout = 10 * time.Second

// ServeConfig is the named parameter bundle for ServeHTTP. A struct keeps the
// call sites readable at this many dependencies and lets a caller state only
// what it has; zero values preserve the existing "unwired" degradation.
type ServeConfig struct {
	Addr        string
	Create      *sandbox.CreateSandbox
	Run         *cmdp.RunCommand
	Stop        *sandbox.StopSandbox
	Repo        *sandbox.Repo
	Images      daemon.ImageMapSource
	Deps        sandbox.Deps
	CmdDeps     cmdp.Deps
	SnapDeps    snapshot.Deps
	Sessions    *session.Catalogue
	BackendName string
	GIDPolicy   kernel.UserGroupPolicy
	AuthToken   string
	ChrootBase  string
	DNS         []string
	Reload      ReloadConfig
	Logw        io.Writer
	// ShutdownTimeout bounds the post-cancel shutdown wait for in-flight
	// requests and detached command drains. Zero uses defaultShutdownTimeout.
	ShutdownTimeout time.Duration
}

// ServeHTTP runs the Vercel-compatible API until ctx is cancelled.
//
// It is exported for the test that asserts the auth refusal fires BEFORE the
// listener is bound and before the chroot-base lock is taken: that ordering is a
// property of this function, and the test has to call it directly to hold a nil
// dependency set and observe that nothing was touched.
//
// The listener is bound BEFORE serving, so a port already in use fails startup
// with the address rather than being discovered by the first client, and the
// address actually bound is what gets logged (":0" is a legitimate request and
// only the listener knows what it became).
//
// Shutdown waits for in-flight requests: a create that is halfway through
// materialising an image is a real VM on a real host, and abandoning it on
// Ctrl-C would leak it. The timeout is the backstop for a wedged request.
func ServeHTTP(ctx context.Context, cfg ServeConfig) error {
	// The token is checked HERE, before the server is built and before
	// net.Listen, not inside the handler. main already refused to get this far
	// without one; the repeat is because serveHTTP is a seam a test (or a
	// future caller) can reach directly, and the window it closes is a real one:
	// a server that bound first and discovered its missing credential later
	// would be reachable for as long as the check took.
	//
	// An empty token is refused here rather than left to SetAuthToken's panic:
	// a startup failure is an error with a message, not a stack trace.
	if strings.TrimSpace(cfg.AuthToken) == "" {
		return fmt.Errorf("-auth-token is required (or set %s): this API creates and "+
			"drives sandboxes as root, so the daemon will not start without a shared bearer "+
			"token", options.AuthTokenEnvName())
	}

	// Guest fs/stdin wiring is resolved BEFORE the server is built and before
	// the lock/listener: the concrete machine registry is a precondition of
	// SetFileSystem/SetStdinWriter (both panic on nil), so a missing registry is
	// a startup error naming it rather than a panic or a silent drop. The fake
	// backend leaves the guest wiring unset, so both routes keep answering their
	// typed 501 there.
	fsAgent := wiring.FileSystem(cfg.BackendName, cfg.CmdDeps.Control)
	stdinWriter := wiring.StdinWriter(cfg.BackendName, cfg.CmdDeps.Control)
	signaller := wiring.Signaller(cfg.BackendName, cfg.CmdDeps.Control)
	var machines *sandbox.Machines
	if fsAgent != nil || stdinWriter != nil || signaller != nil {
		m, ok := cfg.Deps.Machines.(*sandbox.Machines)
		if !ok || m == nil {
			return fmt.Errorf("daemon: guest filesystem/stdin wiring requires a non-nil *sandbox.Machines machine registry in Deps.Machines (got %T)", cfg.Deps.Machines)
		}
		machines = m
	}

	srv := daemon.NewSandboxServer(cfg.Create, cfg.Repo, cfg.Images, daemon.ServerOptions{AuthToken: cfg.AuthToken})
	srv.SetCommandRunner(cfg.Run)
	srv.SetStopRunner(cfg.Stop)
	srv.SetDeleteRunner(sandbox.NewDeleteSandbox(cfg.Deps, cfg.Repo))
	// The resume use case is built from the same Deps and repo as create, stop
	// and run: it is constructed HERE from ServeConfig rather than passed in as
	// another field. It is wired, not optional: GET ?resume=true is how a client
	// answers the 410 sandbox_stopped the session routes emit, and an unwired
	// server would answer that 410 forever.
	wireResumeAndFork(srv, cfg)
	// The explicit-snapshot service is wired from the same Deps and repo, and
	// for the same reason: the four snapshot routes are the surface an SDK
	// client takes to capture a session and then boot a new sandbox from it, and
	// an unwired server would answer every one of them 501 while the use cases
	// underneath were perfectly capable.
	snapSvc := snapshot.NewSnapshotService(cfg.SnapDeps, cfg.Repo)
	srv.SetSnapshots(snapSvc)
	// The ended-session catalogue is restored before this server exists; it is
	// attached here, once, with the view store this server renders from, so a
	// later resume appends the session it ended with the fields that session was
	// created with.
	if cfg.Sessions != nil {
		srv.SetSessions(cfg.Sessions)
		srv.AttachSessions(cfg.Sessions)
	}
	// The -gid-policy the process was started with reaches every sandbox created
	// through the API. This is the path `make conformance` and every SDK client
	// take, so without it the flag would be observable only in run()'s demo and
	// the setting would be inert where it actually matters.
	srv.SetGIDPolicy(cfg.GIDPolicy)
	// The resolved guest resolvers reach every sandbox created through the API
	// for the same reason: this is the path `make conformance` and every SDK
	// client take, so without it -dns would be observable only in run()'s demo
	// and the setting would be inert exactly where it matters. There is no
	// default filled in here: an empty list is refused by the use case before
	// anything boots.
	srv.SetDNS(cfg.DNS)
	// fs/write, fs/read and fs/mkdir all run their commands on the agent
	// channel inside the container. The real backend wires it; the fake leaves it
	// unset so all three routes answer a typed 501 instead of reporting bytes and
	// directories that do not exist. fs/write used to be wired separately, to a
	// CopyFile writer whose bytes no container could see.
	if fsAgent != nil {
		srv.SetFileSystem(fsAgent, machines)
	}
	// The stdin route writes into a command started earlier, so it needs the
	// guest channel and the machine registry — same rule again: the real backend
	// wires it, the fake leaves it unset and the route answers a typed 501
	// instead of reporting bytesWritten for a pipe that does not exist.
	if stdinWriter != nil {
		srv.SetStdinWriter(stdinWriter, machines)
	}
	if signaller != nil {
		srv.SetSignaller(signaller, machines)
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
	sweeper, _ := cfg.Deps.Runtime.(backend.OrphanSweeper)
	// The netns reconcile is the sibling assertion, for the same reason: the
	// fake network adapter has no namespaces, so the concept stays out of the
	// port. The fake backend IDs restart at sb-1 each process (deterministic
	// fake.NewIDs()), while the real backend mints random IDs (wiring.RandomIDs);
	// the reconcile still runs because a surviving <NetNSDir> from a previous
	// daemon and user-chosen sandbox names can collide.
	netnsRec, _ := cfg.Deps.Network.(backend.NetNSReconciler)
	lock, lerr := backend.StartupSweepLogged(ctx, cfg.BackendName, cfg.ChrootBase, sweeper, func(f string, a ...any) {
		fmt.Fprintf(writerOr(cfg.Logw, os.Stderr), f+"\n", a...)
	}, netnsRec)
	if lerr != nil {
		return lerr
	}
	if lock != nil {
		// Deliberately never closed while serving: the flock IS the ownership
		// claim, and closing it would let a second daemon in.
		defer lock.Close()
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}

	// Expired snapshots are hidden from every client-facing reader, but hiding
	// a record does not reclaim its rootfs copy. A periodic ticker does it while
	// the process runs; it starts only after every refusal path, the startup
	// sweep and the listener are behind us, and it is stopped and waited for
	// before ServeHTTP returns.
	reaper, rerr := StartSnapshotReaper(ctx, SnapshotReaperConfig{
		Service:  snapSvc,
		Logw:     cfg.Logw,
		Interval: snapshotReapInterval,
	})
	if rerr != nil {
		_ = ln.Close()
		return rerr
	}
	defer reaper.Stop()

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
		fmt.Fprintf(writerOr(cfg.Logw, os.Stdout), "serving the Vercel-compatible API on http://%s (image map: %s)\n", ln.Addr(), cfg.Images.Source)
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()

	for ctx.Err() == nil {
		select {
		case err := <-errc:
			return err
		case <-ctx.Done():
		case <-cfg.Reload.Signals:
			cfg.Reload.Apply(srv, cfg.Deps.Runtime, cfg.Logw)
		}
	}

	shutdownTimeout := cfg.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = defaultShutdownTimeout
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down the HTTP server: %w", err)
	}
	// Detached commands and disconnected streams are tracked background work
	// that Shutdown does not know about. Wait for their drains under the SAME
	// shutdown deadline, so Finish/Close are recorded for commands already
	// answered 200 while the total wait stays bounded; a timeout is reported
	// rather than hanging.
	if err := srv.Drain(shutdownCtx); err != nil {
		return fmt.Errorf("wait for detached command streams to drain: %w", err)
	}
	fmt.Fprintln(writerOr(cfg.Logw, os.Stdout), "HTTP server stopped")
	return nil
}

// SnapshotReaperService is the reaping operation the daemon-lifetime reaper
// loop drives.
type SnapshotReaperService interface {
	ReapExpired(ctx context.Context) (int, error)
}

// SnapshotReaperConfig is the named parameter bundle for StartSnapshotReaper.
type SnapshotReaperConfig struct {
	Service SnapshotReaperService
	Logw    io.Writer
	// Interval is how often the reaper runs. A non-positive value uses the
	// production default (snapshotReapInterval).
	Interval time.Duration
	// NewTicker builds the tick source for Interval and returns the tick
	// channel plus its stop function. Nil uses time.NewTicker(Interval).
	NewTicker func(time.Duration) (<-chan time.Time, func())
}

// SnapshotReaper is a running snapshot reaper loop.
type SnapshotReaper struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// StartSnapshotReaper starts the daemon-lifetime snapshot reaper. Stop cancels
// it and waits for its goroutine to exit; Done is closed once it has. A nil
// Service is refused with an error; a non-positive Interval uses the production
// default.
func StartSnapshotReaper(ctx context.Context, cfg SnapshotReaperConfig) (*SnapshotReaper, error) {
	if cfg.Service == nil {
		return nil, fmt.Errorf("snapshot reaper: Service is nil")
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = snapshotReapInterval
	}
	var ticks <-chan time.Time
	var stopTicker func()
	if cfg.NewTicker != nil {
		ticks, stopTicker = cfg.NewTicker(interval)
	} else {
		ticker := time.NewTicker(interval)
		ticks = ticker.C
		stopTicker = ticker.Stop
	}
	reapCtx, cancel := context.WithCancel(ctx)
	r := &SnapshotReaper{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		if stopTicker != nil {
			defer stopTicker()
		}
		for {
			select {
			case <-reapCtx.Done():
				return
			case <-ticks:
				if _, err := cfg.Service.ReapExpired(reapCtx); err != nil {
					fmt.Fprintf(writerOr(cfg.Logw, os.Stderr), "snapshot reaper: %v\n", err)
				}
			}
		}
	}()
	return r, nil
}

// Done is closed once the reaper goroutine has exited.
func (r *SnapshotReaper) Done() <-chan struct{} {
	return r.done
}

// Stop cancels the reaper loop and waits for its goroutine to exit.
func (r *SnapshotReaper) Stop() {
	r.cancel()
	<-r.done
}
