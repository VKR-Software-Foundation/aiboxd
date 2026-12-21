package install

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sdkcmd"
	"aiboxd/internal/adapters/outbound/host/install"
)

// This file is the COMMAND SURFACE of `aiboxd install` and `aiboxd uninstall`: the
// flags, the privilege check, the usage page and the mapping from the installer's
// result to an exit code.
//
// The tree that gets written is internal/adapters/outbound/host/install's, and none of this file names
// a destination path: the layout, the preflight, the atomic rename and the symlink
// are that package's, tested there against a seam that can fail each step.

// Run is `aiboxd install`. The root check is separate so a test can pass a
// DESTDIR it owns.
func Run(args []string, stdout, stderr io.Writer) int {
	opts := install.DefaultOpts()
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Prefix, "prefix", opts.Prefix, "installation prefix")
	fs.StringVar(&opts.DestDir, "destdir", opts.DestDir, "staging root prepended to every written path")
	fs.StringVar(&opts.AssetsPrefix, "assets-prefix", opts.AssetsPrefix, "where the five assets are installed")
	fs.StringVar(&opts.AssetsDir, "assets-dir", opts.AssetsDir, "the asset tree to copy from")
	fs.StringVar(&opts.UnitDir, "unitdir", opts.UnitDir, "where aiboxd.service is installed")
	fs.StringVar(&opts.ConfigDir, "configdir", opts.ConfigDir, "where config.toml.example is installed")
	fs.StringVar(&opts.SourceDir, "source", "", "checkout holding contrib/aiboxd.service and the built binary")
	fs.StringVar(&opts.BinarySource, "binary", "", "the aiboxd binary to install")
	var configPath string
	fs.StringVar(&configPath, options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")

	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n\n%s", err, Usage())
		return options.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd install: unexpected argument %q\n\n%s", fs.Arg(0), Usage())
		return options.ExitUsage
	}
	if help {
		fmt.Fprint(stdout, Usage())
		return options.ExitOK
	}

	// Default the two source paths from the checkout when they were not given.
	// The module may be the repo root or one level in (this repository's
	// aiboxd/), so the candidate is accepted only when contrib/ is actually there.
	if opts.SourceDir == "" {
		root, err := sdkcmd.FindRepoRoot()
		if err != nil {
			fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
			fmt.Fprintln(stderr, "        pass -source with the checkout that holds contrib/aiboxd.service")
			return options.ExitFail
		}
		for _, cand := range []string{root, filepath.Join(root, "aiboxd")} {
			if sdkcmd.FileExists(filepath.Join(cand, "contrib", "aiboxd.service")) {
				opts.SourceDir = cand
				break
			}
		}
		if opts.SourceDir == "" {
			fmt.Fprintf(stderr, "aiboxd install: no contrib/aiboxd.service under %s\n", root)
			fmt.Fprintln(stderr, "        pass -source with the checkout that holds it")
			return options.ExitFail
		}
	}
	if opts.BinarySource == "" {
		opts.BinarySource = filepath.Join(opts.SourceDir, "aiboxd")
	}

	if os.Geteuid() != 0 && opts.DestDir == "" {
		fmt.Fprintln(stderr, "aiboxd install: installing into the live system needs root")
		fmt.Fprintln(stderr, "        re-run under sudo, or pass -destdir to stage a tree")
		return options.ExitFail
	}
	return install.Run(opts, stdout, stderr)
}

// UninstallRun is `aiboxd uninstall`: remove exactly what install writes.
func UninstallRun(args []string, stdout, stderr io.Writer) int {
	opts := install.DefaultOpts()
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Prefix, "prefix", opts.Prefix, "installation prefix")
	fs.StringVar(&opts.DestDir, "destdir", opts.DestDir, "staging root prepended to every removed path")
	fs.StringVar(&opts.AssetsPrefix, "assets-prefix", opts.AssetsPrefix, "where the five assets were installed")
	fs.StringVar(&opts.UnitDir, "unitdir", opts.UnitDir, "where aiboxd.service was installed")
	fs.StringVar(&opts.ConfigDir, "configdir", opts.ConfigDir, "where config.toml.example was installed")
	var configPath string
	fs.StringVar(&configPath, options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")

	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n\n%s", err, UninstallUsage())
		return options.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd uninstall: unexpected argument %q\n\n%s", fs.Arg(0), UninstallUsage())
		return options.ExitUsage
	}
	if help {
		fmt.Fprint(stdout, UninstallUsage())
		return options.ExitOK
	}
	if os.Geteuid() != 0 && opts.DestDir == "" {
		fmt.Fprintln(stderr, "aiboxd uninstall: removing from the live system needs root")
		return options.ExitFail
	}
	return install.Uninstall(opts, stdout, stderr)
}

// Usage() is `aiboxd install -h`.
func Usage() string {
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	o := install.DefaultOpts()
	fs.String("prefix", o.Prefix, "installation prefix")
	fs.String("destdir", o.DestDir, "staging root prepended to every written path")
	fs.String("assets-prefix", o.AssetsPrefix, "where the five assets are installed")
	fs.String("assets-dir", o.AssetsDir, "the asset tree to copy from")
	fs.String("unitdir", o.UnitDir, "where aiboxd.service is installed")
	fs.String("configdir", o.ConfigDir, "where config.toml.example is installed")
	fs.String("source", "", "checkout holding contrib/aiboxd.service and the built binary")
	fs.String("binary", "", "the aiboxd binary to install")
	fs.String(options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	fs.Bool("h", false, "print this page")
	fs.Bool("help", false, "print this page")
	return options.PlainCommandPage("install",
		"Install the binary, systemd unit, config example and the five VM assets.",
		fs, []string{
			"  aiboxd install -assets-dir assets",
			"  aiboxd install -destdir /tmp/stage -prefix /usr",
		})
}

// UninstallUsage() is `aiboxd uninstall -h`.
func UninstallUsage() string {
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	o := install.DefaultOpts()
	fs.String("prefix", o.Prefix, "installation prefix")
	fs.String("destdir", o.DestDir, "staging root prepended to every removed path")
	fs.String("assets-prefix", o.AssetsPrefix, "where the five assets were installed")
	fs.String("unitdir", o.UnitDir, "where aiboxd.service was installed")
	fs.String("configdir", o.ConfigDir, "where config.toml.example was installed")
	fs.String(options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	fs.Bool("h", false, "print this page")
	fs.Bool("help", false, "print this page")
	return options.PlainCommandPage("uninstall", "Remove exactly what install wrote.",
		fs, []string{"  aiboxd uninstall"})
}
