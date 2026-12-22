package help

import (
	"flag"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// Section is one titled block of this binary's manual pages.
type Section = ui.Section

// HelpWrapColumn is ui's wrap column, under the name the man-page tests use.
const HelpWrapColumn = ui.WrapColumn

// ManualPage renders sections as a man page's body.
func ManualPage(sections ...Section) string {
	return ui.ManualPage(sections...)
}

// ExitStatusLines is the EXIT STATUS block.
func ExitStatusLines() []string {
	return ui.ExitStatusLines()
}

// RequiredFlagNames is the set of flags the real backend's preflight refuses to
// start without.
func RequiredFlagNames(name string) bool {
	return requiredFlags()[name]
}

func requiredFlags() map[string]bool {
	required := map[string]bool{model.AuthTokenFlag: true}
	o := flags.NewFlagSetOptions()
	if err := assets.ResolveDefaultAssets(o); err != nil {
		return required
	}
	for _, name := range []string{"jailer", "firecracker", "kernel", "rootfs"} {
		if !assetsResolve(name, o) {
			required[name] = true
		}
	}
	for _, name := range []string{"chroot-base", "cache-dir"} {
		if flags.FlagDefault(name) == "" {
			required[name] = true
		}
	}
	return required
}

func assetsResolve(name string, o *model.Options) bool {
	for _, a := range []struct {
		name string
		v    string
	}{
		{"jailer", o.JailerPath.Value},
		{"firecracker", o.ExecPath.Value},
		{"kernel", o.KernelPath.Value},
		{"rootfs", o.RootFSPath.Value},
	} {
		if a.name == name {
			return a.v != ""
		}
	}
	return false
}

// CommandPage is `<cmd> -h`: the command's own page, rendered by ui.
func CommandPage(cmd, description string, fs *flag.FlagSet, extra, tail []Section) string {
	return ui.CommandPageWithExitStatus("aiboxd", "aiboxd ", cmd, description, fs,
		nil, "RUN OPTIONS", extra, tail, ExitStatusLines(), commandExamples(cmd),
		[]string{"  aiboxd(8)"}, "")
}

// ClientCommandPage is the page for a daemon-client command: the connection
// flags plus the command's own, under OPTIONS rather than RUN OPTIONS.
func ClientCommandPage(cmd, description string, fs *flag.FlagSet, extra, tail []Section) string {
	return ui.CommandPageWithExitStatus("aiboxd", "aiboxd ", cmd, description, fs,
		nil, "OPTIONS", extra, tail, ExitStatusLines(), commandExamples(cmd),
		[]string{"  aiboxd(8)"}, "")
}

// PlainCommandPage is CommandPage for a command whose flags are not the daemon's
// RUN OPTIONS.
func PlainCommandPage(cmd, description string, fs *flag.FlagSet, examples []string) string {
	return ui.CommandPage("aiboxd", "aiboxd ", cmd, description, fs,
		nil, "OPTIONS", nil, nil, examples,
		[]string{"  aiboxd(8)"})
}

// CommandExamples is a command's EXAMPLES block.
func CommandExamples(cmd string) []string {
	return commandExamples(cmd)
}

// CommandExamplesPage is the EXAMPLES block for a command page rendered by PlainCommandPage.
func CommandExamplesPage(cmd string) []string { return commandExamples(cmd) }

func commandExamples(cmd string) []string {
	switch cmd {
	case "run":
		return []string{
			"  aiboxd run -backend=fake",
			"  aiboxd -config /etc/aiboxd/config.toml run",
			"  aiboxd run -backend=real -chroot-base=/var/lib/aiboxd -cache-dir=/var/cache/aiboxd",
		}
	case "status":
		return []string{
			"  aiboxd status",
			"  aiboxd status --quiet",
			"  aiboxd -config /etc/aiboxd/config.toml status",
		}
	}
	return []string{"  aiboxd " + cmd}
}

// DNSSection is `run`'s reference block for -dns.
func DNSSection() Section {
	return Section{Header: "DNS", Lines: ui.WrapParagraph(
		"-dns takes the upstream nameservers the guest should use; with the flag unset " +
			"AIBOXD_DNS supplies them, and with neither the host's resolver is consulted. " +
			"systemd-resolved's stub, 127.0.0.53, is refused in every position: it answers " +
			"only on lo, and a sandbox network namespace has its own lo, so a guest handed " +
			"that address has no DNS at all.")}
}

// RealBackendSection is `run`'s extended reference block.
func RealBackendSection() Section {
	return Section{Header: "REAL BACKEND", Lines: ui.WrapParagraph(
		"-backend=real refuses to start unless -chroot-base and -cache-dir are set and " +
			"every asset path exists: -jailer, -firecracker, -kernel and -rootfs, each " +
			"resolved against -" + model.AssetsDirFlag + " (default " + assets.InstalledAssetsDir() + ") " +
			"rather than the working directory, so a service unit may start in any " +
			"directory. Serving the API (-http) needs a token from -auth-token, " +
			"AIBOXD_AUTH_TOKEN or the config file; with none of them the daemon " +
			"generates one, writes it to the token file (default " + assets.DefaultTokenPath() +
			", set by -" + model.TokenFileFlag + "), and prints that path, never the value. " +
			"The token is mode 0600 root:root when the daemon generates it; `aiboxd install` " +
			"widens it to 0640 root:aiboxd when the aiboxd group exists. An explicitly empty -auth-token is " +
			"refused rather than generated over. The fake backend needs none of this, " +
			"which is why it is the default and what `make conformance` exercises.")}
}
