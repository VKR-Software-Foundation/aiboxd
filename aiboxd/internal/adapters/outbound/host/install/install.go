package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/outbound/host/install/config"
	"aiboxd/internal/adapters/outbound/host/install/identity"
	"aiboxd/internal/adapters/outbound/host/install/preflight"
	"aiboxd/internal/adapters/outbound/host/install/systemd"
	"aiboxd/internal/adapters/outbound/host/install/write"
)

// This file is `aiboxd install` and `aiboxd uninstall`: what `make install` used
// to do in shell.
//
// WHY IT IS IN THE BINARY. The target built the daemon, substituted an absolute
// path into the unit's <BINARY> placeholder, generated a config example, copied
// exactly five assets and re-created one symlink. Every step is a promise about
// the tree a deployment runs, and a promise expressed in `node -e` and `install(1)`
// is one an operator without node cannot keep. The binary keeps it now.
//
// THE TWO RULES THIS FILE DOES NOT BREAK:
//
//  1. NOTHING IS WRITTEN BEFORE THE ASSETS ARE CHECKED. A unit installed beside no
//     assets is a service systemd restarts forever, so the preflight runs first and
//     a missing asset is a failure with no partial tree behind it.
//  2. UNINSTALL REMOVES EXACTLY WHAT INSTALL WROTE. It never removes the asset ROOT:
//     `rm -rf /usr/share/aiboxd/assets` would delete an operator's own tree at a
//     path this command merely shares.
//
// DESTDIR/«prefix» IS THE PACKAGING SHAPE the Makefile already had: an empty
// DESTDIR installs into the live system, and a staged one lets a test prove the
// whole tree under t.TempDir() without touching a single system path.

// Run is the body of an install, separate from flag parsing so a test drives it
// with a DESTDIR it owns and no privilege check.
func Run(opts *Opts, stdout, stderr io.Writer) int {
	// The architecture check runs BEFORE the preflight: on an unsupported arch
	// fetch.Plan is empty, so an existence-only loop would pass vacuously and
	// write a partial tree. Refuse with the host and supported arch named.
	if err := opts.FetchDeps.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}

	if err := validateBackend(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}
	if err := preflight.ValidateOptsPaths(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}
	if err := preflight.ValidateRuntimeDirs(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}

	// THE PREFLIGHT, before a single write. An absent, non-regular or unreadable
	// asset, a dangling kernel link, and a dangling config.toml symlink are all
	// refused here, so a failed install leaves nothing behind.
	if code := preflight.PreflightAssets(opts, stderr); code != ExitOK {
		return code
	}
	existingConfig, configExists, configMode, configTarget, code := preflight.PreflightConfig(opts, stderr)
	if code != ExitOK {
		return code
	}
	assetsPrefix := resolvedAssetsPrefix(opts)
	recordedAssetsPrefix := ""
	if configExists {
		// Read the unit's record BEFORE step 2 rewrites it with the new prefix.
		recordedAssetsPrefix = preflight.RecordedUnitAssetsPrefix(opts)
	}
	if code := preflight.PreflightWritable(opts, assetsPrefix, stderr); code != ExitOK {
		return code
	}

	unit, execStart, code := systemd.RenderUnit(opts, assetsPrefix, stderr)
	if code != ExitOK {
		return code
	}

	// 1. The binary.
	binDst := filepath.Join(opts.Prefix, "bin", "aiboxd")
	if code := write.File(opts, opts.BinarySource, binDst, 0o755, stderr); code != 0 {
		return code
	}
	// 2. The unit.
	unitDir := opts.ResolvedUnitDir()
	if code := write.Content(opts, filepath.Join(unitDir, "aiboxd.service"), unit, 0o644, stderr); code != 0 {
		return code
	}
	// 3. The config example, and the real config when absent.
	// The firewall backend is DETECTED, not assumed: one probe serves both the
	// generated example and an existing file that does not name one, so the two
	// cannot disagree about this host. probeFailed remembers that the value came
	// from the fallback rather than the host, which is what reportFirewallBackend
	// reports.
	firewallBackend, probeFailed := detectFirewallBackend(opts, stderr)
	configBody := config.ExampleWithPaths(assetsPrefix, resolvedStateDir(opts), resolvedLogFile(opts), resolvedBackend(opts), firewallBackend)
	if code := write.Content(opts, filepath.Join(opts.ConfigDir, "config.toml.example"), configBody, 0o644, stderr); code != 0 {
		return code
	}
	configPath := filepath.Join(opts.ConfigDir, "config.toml")
	if !configExists {
		if code := write.Content(opts, configPath, configBody, 0o644, stderr); code != 0 {
			return code
		}
		reportFirewallBackend(stderr, configPath, firewallBackend, probeFailed)
	} else if updated, changed := config.RewriteExistingConfig(
		string(existingConfig), opts.AssetsPrefix, assetsPrefix, resolvedBackend(opts), opts.BackendSet, firewallBackend, recordedAssetsPrefix,
	); changed {
		fullConfig := opts.Under(configPath)
		if configTarget != "" {
			fullConfig = configTarget
		}
		if code := write.ContentAt(opts, fullConfig, updated, configMode, stderr); code != 0 {
			return code
		}
		// Only when the write really happened AND the key is new to this file:
		// RewriteExistingConfig drops the edit for a file that already names it,
		// so reaching here with the key absent is exactly the insertion case.
		if _, presentBefore := config.TopLevelValue(string(existingConfig), "firewall-backend"); !presentBefore {
			reportFirewallBackend(stderr, fullConfig, firewallBackend, probeFailed)
		}
	}
	// 4. The five assets, the kernel link last and as a LINK.
	for _, rel := range planAssetsFor(opts) {
		src := filepath.Join(opts.AssetsDir, rel)
		dst := filepath.Join(assetsPrefix, rel)
		if rel == kernelLinkRel {
			if err := Symlink(opts, dst, kernelLinkTarget); err != nil {
				fmt.Fprintf(stderr, "aiboxd install: link %s: %v\n", dst, err)
				return ExitFail
			}
			continue
		}
		if code := write.File(opts, src, dst, 0o755, stderr); code != 0 {
			return code
		}
	}

	// The link has to resolve, or the daemon's -kernel default points at nothing.
	if _, err := os.Stat(opts.Under(filepath.Join(assetsPrefix, kernelLinkRel))); err != nil {
		fmt.Fprintf(stderr, "FAILED: the installed vmlinux.container symlink dangles; "+
			"the daemon's -kernel default points at it\n")
		return ExitFail
	}

	if err := write.CreateRuntimeDirs(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}
	groupReady := false
	if opts.DestDir == "" {
		gid, ready, code := identity.EnsureGroup(opts, stderr)
		if code != ExitOK {
			return code
		}
		groupReady = ready
		if ready {
			if code := identity.EnsureToken(opts, gid, stderr); code != ExitOK {
				return code
			}
		}
	}

	fmt.Fprintln(stdout, "\ninstalled:")
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.Prefix, "bin", "aiboxd")))
	fmt.Fprintf(stdout, "  %s  (ExecStart=%s)\n", opts.Under(filepath.Join(unitDir, "aiboxd.service")), execStart)
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.ConfigDir, "config.toml.example")))
	// config.toml is listed either because install wrote it or because it was
	// already there and is being preserved; both cases leave a file to name.
	fmt.Fprintf(stdout, "  %s\n", opts.Under(configPath))
	fmt.Fprintf(stdout, "  %s/  (%d files)\n\n", opts.Under(assetsPrefix), len(planAssetsFor(opts)))
	if opts.DestDir == "" && groupReady {
		identity.PrintGroupInstruction(stdout)
	}
	if opts.DestDir == "" {
		if code := systemd.ActivateUnit(opts, filepath.Join(unitDir, "aiboxd.service"), stderr); code != ExitOK {
			return code
		}
	}
	return ExitOK
}
