package install

import (
	"fmt"
	"io"
	"os"

	"aiboxd/internal/adapters/inbound/cli/options"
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
	fs.StringVar(&opts.UnitDir, "unitdir", opts.UnitDir, "where aiboxd.service is installed (default <prefix>/lib/systemd/system)")
	fs.StringVar(&opts.ConfigDir, "configdir", opts.ConfigDir, "where config.toml and config.toml.example are installed")
	fs.StringVar(&opts.StateDir, "state-dir", opts.StateDir, "daemon state directory written into config.toml")
	fs.StringVar(&opts.LogFile, "log-file", opts.LogFile, "daemon log file written into config.toml")
	fs.Var(newBackendValue(&opts.BackendSet, &opts.Backend), "backend",
		"daemon backend written into config.toml (fake or real)")
	fs.StringVar(&opts.BinarySource, "binary", "", "the aiboxd binary to install (default: the running executable)")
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

	// With no -binary, install the executable that is running this command. The
	// unit template is embedded, so neither half needs a checkout beside it.
	if opts.BinarySource == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintf(stderr, "aiboxd install: locate the running executable: %v\n", err)
			fmt.Fprintln(stderr, "        pass -binary with the aiboxd binary to install")
			return options.ExitFail
		}
		opts.BinarySource = exe
	}

	if os.Geteuid() != 0 && opts.DestDir == "" {
		fmt.Fprintln(stderr, "aiboxd install: installing into the live system needs root")
		fmt.Fprintln(stderr, "        re-run under sudo, or pass -destdir to stage a tree")
		return options.ExitFail
	}
	return install.Run(opts, stdout, stderr)
}

// backendValue is install's -backend: a string that also records whether the
// flag was written, so an existing config.toml is rewritten only when the
// operator named the backend explicitly. The value is seeded with the default
// so the flag's page shows the same default as before.
type backendValue struct {
	set   *bool
	value *string
}

func (v *backendValue) String() string { return *v.value }

func (v *backendValue) Set(s string) error {
	*v.value = s
	*v.set = true
	return nil
}

// newBackendValue seeds value with the default and returns the binding.
func newBackendValue(set *bool, value *string) *backendValue {
	*value = install.BackendFake
	return &backendValue{set: set, value: value}
}

// UninstallRun is `aiboxd uninstall`: remove exactly what install writes.
func UninstallRun(args []string, stdout, stderr io.Writer) int {
	opts := install.DefaultOpts()
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Prefix, "prefix", opts.Prefix, "installation prefix")
	fs.StringVar(&opts.DestDir, "destdir", opts.DestDir, "staging root prepended to every removed path")
	fs.StringVar(&opts.AssetsPrefix, "assets-prefix", opts.AssetsPrefix, "where the five assets were installed")
	fs.StringVar(&opts.UnitDir, "unitdir", opts.UnitDir, "where aiboxd.service was installed (default <prefix>/lib/systemd/system)")
	fs.StringVar(&opts.ConfigDir, "configdir", opts.ConfigDir, "where config.toml and config.toml.example were installed")
	fs.StringVar(&opts.StateDir, "state-dir", opts.StateDir, "daemon state directory (removed by -purge)")
	fs.StringVar(&opts.LogFile, "log-file", opts.LogFile, "daemon log file (removed by -purge)")
	fs.BoolVar(&opts.Purge, "purge", false, "also remove config.toml, the daemon state directory and its log file")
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
	fs.String("unitdir", o.UnitDir, "where aiboxd.service is installed (default <prefix>/lib/systemd/system)")
	fs.String("configdir", o.ConfigDir, "where config.toml and config.toml.example are installed")
	fs.String("state-dir", o.StateDir, "daemon state directory written into config.toml")
	fs.String("log-file", o.LogFile, "daemon log file written into config.toml")
	fs.String("backend", o.Backend, "daemon backend written into config.toml (fake or real)")
	fs.String("binary", "", "the aiboxd binary to install (default: the running executable)")
	fs.String(options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	fs.Bool("h", false, "print this page")
	fs.Bool("help", false, "print this page")
	return options.PlainCommandPage("install",
		"Install the binary, systemd unit, config and the five VM assets.",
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
	fs.String("unitdir", o.UnitDir, "where aiboxd.service was installed (default <prefix>/lib/systemd/system)")
	fs.String("configdir", o.ConfigDir, "where config.toml and config.toml.example were installed")
	fs.String("state-dir", o.StateDir, "daemon state directory (removed by -purge)")
	fs.String("log-file", o.LogFile, "daemon log file (removed by -purge)")
	fs.Bool("purge", false, "also remove config.toml, the daemon state directory and its log file")
	fs.String(options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	fs.Bool("h", false, "print this page")
	fs.Bool("help", false, "print this page")
	return options.PlainCommandPage("uninstall", "Remove exactly what install wrote. With -purge, also remove config.toml, the daemon state directory and its log file.",
		fs, []string{"  aiboxd uninstall", "  aiboxd uninstall -purge"})
}
