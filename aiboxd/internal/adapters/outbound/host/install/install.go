package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/contrib"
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
	if err := validateOptsPaths(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}
	if err := validateRuntimeDirs(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}

	// THE PREFLIGHT, before a single write. An absent, non-regular or unreadable
	// asset, a dangling kernel link, and a dangling config.toml symlink are all
	// refused here, so a failed install leaves nothing behind.
	if code := preflightAssets(opts, stderr); code != ExitOK {
		return code
	}
	existingConfig, configExists, configMode, code := preflightConfig(opts, stderr)
	if code != ExitOK {
		return code
	}
	assetsPrefix := resolvedAssetsPrefix(opts)
	if code := preflightWritable(opts, assetsPrefix, stderr); code != ExitOK {
		return code
	}

	// The unit template is embedded in the binary, so an installed binary needs
	// no checkout beside it. <BINARY>, <CONFIG_PATH> and <ASSETS_DIR> are
	// substituted with the LIVE paths, never the DESTDIR-prefixed ones.
	tmpl := contrib.ServiceUnit
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if !strings.Contains(tmpl, placeholder) {
			fmt.Fprintf(stderr, "aiboxd install: embedded aiboxd.service has no %s placeholder\n", placeholder)
			return ExitFail
		}
	}
	execStart := filepath.Join(opts.Prefix, "bin", "aiboxd")
	// The config path and the asset root are DERIVED from the install options, so
	// a --configdir or --assets-prefix install writes a unit that points at what
	// it actually installed. A hardcoded /etc/aiboxd here is the drift this
	// substitution exists to prevent: the assets would land in one tree and the
	// unit would name another.
	//
	// The binary placeholder is the WHOLE binary path, not a prefix the template
	// appends "/aiboxd" to. The template used to write "<BINARY>/aiboxd" and
	// substitute the prefix, which silently produced ".../bin/aiboxd/aiboxd" for
	// any prefix other than the default. One placeholder, one meaning.
	configPath := filepath.Join(opts.ConfigDir, "config.toml")
	unit := strings.NewReplacer(
		"<BINARY>", execStart,
		"<CONFIG_PATH>", configPath,
		"<ASSETS_DIR>", assetsPrefix,
	).Replace(tmpl)

	// 1. The binary.
	binDst := filepath.Join(opts.Prefix, "bin", "aiboxd")
	if code := file(opts, opts.BinarySource, binDst, 0o755, stderr); code != 0 {
		return code
	}
	// 2. The unit.
	unitDir := opts.ResolvedUnitDir()
	if code := content(opts, filepath.Join(unitDir, "aiboxd.service"), unit, 0o644, stderr); code != 0 {
		return code
	}
	// 3. The config example, and the real config when absent.
	configBody := configExampleWithPaths(assetsPrefix, resolvedStateDir(opts), resolvedLogFile(opts), resolvedBackend(opts))
	if code := content(opts, filepath.Join(opts.ConfigDir, "config.toml.example"), configBody, 0o644, stderr); code != 0 {
		return code
	}
	configWritten := false
	if !configExists {
		if code := content(opts, configPath, configBody, 0o644, stderr); code != 0 {
			return code
		}
		configWritten = true
	} else if updated, changed := rewriteExistingConfig(
		string(existingConfig), opts.AssetsPrefix, assetsPrefix, resolvedBackend(opts), opts.BackendSet,
	); changed {
		if code := content(opts, configPath, updated, configMode, stderr); code != 0 {
			return code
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
		if code := file(opts, src, dst, 0o755, stderr); code != 0 {
			return code
		}
	}

	// The link has to resolve, or the daemon's -kernel default points at nothing.
	if _, err := os.Stat(opts.Under(filepath.Join(assetsPrefix, kernelLinkRel))); err != nil {
		fmt.Fprintf(stderr, "FAILED: the installed vmlinux.container symlink dangles; "+
			"the daemon's -kernel default points at it\n")
		return ExitFail
	}

	if err := createRuntimeDirs(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}
	groupReady := false
	if opts.DestDir == "" {
		gid, ready, code := ensureGroup(opts, stderr)
		if code != ExitOK {
			return code
		}
		groupReady = ready
		if ready {
			if code := ensureToken(opts, gid, stderr); code != ExitOK {
				return code
			}
		}
	}

	fmt.Fprintln(stdout, "\ninstalled:")
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.Prefix, "bin", "aiboxd")))
	fmt.Fprintf(stdout, "  %s  (ExecStart=%s)\n", opts.Under(filepath.Join(unitDir, "aiboxd.service")), execStart)
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.ConfigDir, "config.toml.example")))
	if configWritten || configExists {
		fmt.Fprintf(stdout, "  %s\n", opts.Under(configPath))
	}
	fmt.Fprintf(stdout, "  %s/  (5 files)\n\n", opts.Under(assetsPrefix))
	if opts.DestDir == "" && groupReady {
		printGroupInstruction(stdout)
	}
	if opts.DestDir == "" {
		if code := activateUnit(opts, filepath.Join(unitDir, "aiboxd.service"), stderr); code != ExitOK {
			return code
		}
	}
	return ExitOK
}
