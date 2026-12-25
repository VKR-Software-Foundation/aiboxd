package daemonrun

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/daemon"
)

// This file is the SIGHUP reload path: re-read the config file, apply the keys
// that can change on a running daemon, refuse the ones that cannot, and keep
// serving. SIGHUP is NEVER a shutdown.

// ReloadConfig carries everything a reload needs and the last applied values of
// the vmm no-file pair, which are interdependent: a reload that sets only one
// of them must combine it with the other's current value.
type ReloadConfig struct {
	Signals    <-chan os.Signal
	ConfigPath string
	Startup    *options.Options
	HostHard   uint64
	Logw       io.Writer

	vmmInit    bool
	vmmNoFile  uint64
	vmmCeiling uint64
}

// reloadPlan is one key's validated outcome: the line to log and the action
// that installs the new value on the running daemon.
type reloadPlan struct {
	log string
	run func()
}

// reloadEntry is one config key's reload classification.
//
// ONE TABLE, ONE PLACE. The split is a property of the daemon's wiring, not of
// the config parser: reloadable keys are read per request or per new sandbox,
// so replacing them is a store update; restart-required keys are baked into a
// listener, a jail root, an asset tree or a process identity at startup, so
// applying them would require tearing the process down. Keys absent from this
// table (mem, vcpus, image, paths, ...) are ignored on reload.
type reloadEntry struct {
	key        string
	reloadable bool
	// startup returns the effective startup value in the config file's
	// spelling. It is consulted only for restart-required keys, to avoid
	// refusing a key whose file value matches what the process already runs.
	startup func(*options.Options) string
	// prepare validates the file value and builds the action to install it.
	// It runs before ANY key is applied, so a rejected value cannot leave the
	// daemon half-reloaded.
	prepare func(*ReloadConfig, *daemon.Server, any, *options.Options, options.Value) (reloadPlan, error)
}

var reloadKeys = []reloadEntry{
	// Reloadable: each is consumed per new sandbox or per request.
	{
		key:        "max-sandboxes",
		reloadable: true,
		prepare: func(_ *ReloadConfig, srv *daemon.Server, _ any, reloaded *options.Options, v options.Value) (reloadPlan, error) {
			capacity, err := reloaded.CapacityOf()
			if err != nil {
				return reloadPlan{}, err
			}
			return reloadPlan{
				log: "reloaded: max-sandboxes=" + v.Text(),
				run: func() {
					srv.Create.SetCapacity(capacity)
					if srv.Fork != nil {
						srv.Fork.SetCapacity(capacity)
					}
				},
			}, nil
		},
	},
	{
		key:        "auth-token",
		reloadable: true,
		prepare: func(_ *ReloadConfig, srv *daemon.Server, _ any, _ *options.Options, v options.Value) (reloadPlan, error) {
			token := v.Str
			if strings.TrimSpace(token) == "" {
				return reloadPlan{log: "reload refused: auth-token (empty value)"}, nil
			}
			return reloadPlan{
				log: "reloaded: auth-token=(redacted)",
				run: func() { srv.SetAuthToken(token) },
			}, nil
		},
	},
	{
		key:        "dns",
		reloadable: true,
		prepare: func(_ *ReloadConfig, srv *daemon.Server, _ any, reloaded *options.Options, _ options.Value) (reloadPlan, error) {
			list, err := reloaded.DNSServerList(options.DefaultResolvConfPath(), options.SystemdResolvedUpstreamPath())
			if err != nil {
				return reloadPlan{}, err
			}
			return reloadPlan{
				log: "reloaded: dns=" + strings.Join(list, ","),
				run: func() { srv.SetDNS(list) },
			}, nil
		},
	},
	{
		key:        "vmm-no-file",
		reloadable: true,
		prepare: func(r *ReloadConfig, _ *daemon.Server, runtime any, _ *options.Options, v options.Value) (reloadPlan, error) {
			return reloadPlan{
				log: "reloaded: vmm-no-file=" + v.Text(),
				run: func() {
					_, ceiling := r.vmmPair()
					r.vmmNoFile, r.vmmCeiling, r.vmmInit = uint64(v.Int), ceiling, true
					r.applyNoFile(runtime)
				},
			}, nil
		},
	},
	{
		key:        "vmm-no-file-ceiling",
		reloadable: true,
		prepare: func(r *ReloadConfig, _ *daemon.Server, runtime any, _ *options.Options, v options.Value) (reloadPlan, error) {
			return reloadPlan{
				log: "reloaded: vmm-no-file-ceiling=" + v.Text(),
				run: func() {
					noFile, _ := r.vmmPair()
					r.vmmNoFile, r.vmmCeiling, r.vmmInit = noFile, uint64(v.Int), true
					r.applyNoFile(runtime)
				},
			}, nil
		},
	},
	// Restart-required: baked into startup state, so a changed value is refused.
	{
		key:     "backend",
		startup: func(o *options.Options) string { return o.Backend() },
	},
	{
		key:     "chroot-base",
		startup: func(o *options.Options) string { return o.ChrootBase() },
	},
	{
		key:     "cache-dir",
		startup: func(o *options.Options) string { return o.CacheDir() },
	},
	{
		key:     "assets-dir",
		startup: func(o *options.Options) string { return o.AssetsRoot() },
	},
	{
		key:     "http",
		startup: func(o *options.Options) string { return o.HTTPAddr() },
	},
	{
		key:     "netns-dir",
		startup: func(o *options.Options) string { return o.NetNSDir() },
	},
	{
		// The egress runner picks its iptables/nft frontend when it is built, so a
		// changed value is refused with a restart notice instead of being silently
		// dropped (an unknown key is never logged at all).
		key:     "firewall-backend",
		startup: func(o *options.Options) string { return o.FirewallBackend() },
	},
	{
		key:     "vmm-uid",
		startup: func(o *options.Options) string { return strconv.FormatUint(uint64(o.VMMUID()), 10) },
	},
	{
		key:     "vmm-gid",
		startup: func(o *options.Options) string { return strconv.FormatUint(uint64(o.VMMGID()), 10) },
	},
}

// Apply re-reads the config file and applies what it can, logging every applied
// and refused key. A missing or malformed file is logged and the daemon keeps
// running on its previous values.
func (r *ReloadConfig) Apply(srv *daemon.Server, runtime any, logw io.Writer) {
	w := writerOr(logw, writerOr(r.Logw, os.Stderr))
	if r.ConfigPath == "" {
		fmt.Fprintln(w, "reload: no config file; keeping current values")
		return
	}
	reloaded, _, doc, err := options.ResolveConfigFile(r.ConfigPath)
	if err != nil {
		fmt.Fprintf(w, "reload failed: %v; keeping current values\n", err)
		return
	}

	type step struct {
		log string
		run func()
	}
	var steps []step
	for _, e := range reloadKeys {
		v, present := doc.Top[e.key]
		if !present {
			continue
		}
		if e.reloadable {
			plan, err := e.prepare(r, srv, runtime, reloaded, v)
			if err != nil {
				fmt.Fprintf(w, "reload failed: %v; keeping current values\n", err)
				return
			}
			if plan.log != "" || plan.run != nil {
				steps = append(steps, step{log: plan.log, run: plan.run})
			}
			continue
		}
		if r.Startup == nil || v.Text() != e.startup(r.Startup) {
			steps = append(steps, step{
				log: fmt.Sprintf("reload refused: %s (restart required)", e.key),
			})
		}
	}
	for _, s := range steps {
		if s.run != nil {
			s.run()
		}
		if s.log != "" {
			fmt.Fprintln(w, s.log)
		}
	}
}

func (r *ReloadConfig) vmmPair() (noFile, ceiling uint64) {
	if r.vmmInit {
		return r.vmmNoFile, r.vmmCeiling
	}
	if r.Startup != nil {
		return uint64(r.Startup.VMMNoFile()), uint64(r.Startup.VMMNoFileCeiling())
	}
	return 0, 0
}

func (r *ReloadConfig) applyNoFile(runtime any) {
	noFile, ceiling := r.vmmPair()
	limit := options.JailerNoFile(noFile, ceiling, r.HostHard)
	if setter, ok := runtime.(interface{ SetResourceLimit(string) }); ok {
		setter.SetResourceLimit(fmt.Sprintf("no-file=%d", limit))
	}
}
