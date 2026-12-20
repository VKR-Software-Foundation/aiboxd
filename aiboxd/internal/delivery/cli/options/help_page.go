package options

import (
	"flag"

	cliui "aiboxd/internal/delivery/cli/ui"
)

// This file renders the AIBOXD-SPECIFIC half of every help text the binary
// prints. The layout itself — the man-page frame, the fixed description column,
// the wrap column, the metavariable derivation, the per-command page — is
// internal/delivery/cli/ui, shared with cmd/assets so the two binaries cannot print two
// different shapes of the same document.
//
// It lives in options because every verb package renders a page, and a verb may
// not import another verb (or the root) to reach the renderer.

// Section is one titled block of this binary's manual pages. It is an alias so
// the sections read as they always have; the type itself is ui's, because it
// crosses the package line.
type Section = cliui.Section

// HelpWrapColumn is cliui's wrap column, under the name the man-page tests use.
const HelpWrapColumn = cliui.WrapColumn

// ManualPage renders sections as a man page's body.
func ManualPage(sections ...Section) string {
	return cliui.ManualPage(sections...)
}

// ExitStatusLines is the EXIT STATUS block. It is ui's, shared with cmd/assets:
// the two binaries' codes mean the same three things.
func ExitStatusLines() []string {
	return cliui.ExitStatusLines()
}

// RequiredFlagNames is the set of flags the real backend's preflight refuses to
// start without, derived from that preflight rather than restated: the flags it
// names are exactly the ones an OPTIONS line must mark "(required)".
func RequiredFlagNames(name string) bool {
	return requiredFlags()[name]
}

// requiredFlags builds the required set from the real backend's own asset
// preflight and the API's token rule.
//
// A flag the preflight names is marked only when it has no usable default. The
// marker answers "can the daemon start without me", not "does the real backend
// read me": -kernel and -rootfs default to a path under -assets-dir, so a
// default install needs no flag for them, and marking them would make the
// marker mean something different from what it means on a flag whose default
// is "".
//
// The four asset flags have an EMPTY default on the flag set and a real one
// after resolution (assetroot.go), so the set is built from the RESOLVED
// options, not from the flag registration.
func requiredFlags() map[string]bool {
	required := map[string]bool{authTokenFlag: true}
	o := NewFlagSetOptions()
	if err := o.ResolveDefaultAssets(); err != nil {
		return required
	}
	for _, name := range []string{"jailer", "firecracker", "kernel", "rootfs"} {
		if !assetsResolve(name, o) {
			required[name] = true
		}
	}
	for _, name := range []string{"chroot-base", "cache-dir"} {
		if FlagDefault(name) == "" {
			required[name] = true
		}
	}
	return required
}

// assetsResolve reports whether the asset flag has a usable default.
func assetsResolve(name string, o *Options) bool {
	for _, a := range []struct {
		name string
		v    string
	}{
		{"jailer", o.jailerPath.value},
		{"firecracker", o.execPath.value},
		{"kernel", o.kernelPath.value},
		{"rootfs", o.rootFSPath.value},
	} {
		if a.name == name {
			return a.v != ""
		}
	}
	return false
}

// CommandPage is `<cmd> -h`: the command's own page, rendered by ui. The flags
// it carries are exactly the ones THAT command parses.
func CommandPage(cmd, description string, fs *flag.FlagSet, extra, tail []Section) string {
	return cliui.CommandPageWithExitStatus("aiboxd", "aiboxd ", cmd, description, fs,
		RequiredFlagNames, "RUN OPTIONS", extra, tail, ExitStatusLines(), commandExamples(cmd),
		[]string{"  aiboxd(8)"}, "")
}

// PlainCommandPage is CommandPage for a command whose flags are not the daemon's
// RUN OPTIONS: `install`, `uninstall` and `sdk latest` read a flag set of their
// own, so their block is OPTIONS.
func PlainCommandPage(cmd, description string, fs *flag.FlagSet, examples []string) string {
	return cliui.CommandPage("aiboxd", "aiboxd ", cmd, description, fs,
		RequiredFlagNames, "OPTIONS", nil, nil, examples,
		[]string{"  aiboxd(8)"})
}

// CommandExamples is a command's EXAMPLES block. The fake backend leads for
// `run`, for the same reason the root page leads with it: -backend=real refuses
// to start without -chroot-base and -cache-dir, and a fresh host has neither.
func CommandExamples(cmd string) []string {
	return commandExamples(cmd)
}

// CommandExamplesPage is the EXAMPLES block for a command page rendered by
// PlainCommandPage, exported because that renderer takes it as an argument.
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

// DNSSection is `run`'s reference block for -dns: the environment fallback and
// the stub refusal are facts an OPTIONS phrase cannot carry.
func DNSSection() Section {
	return Section{Header: "DNS", Lines: cliui.WrapParagraph(
		"-dns takes the upstream nameservers the guest should use; with the flag unset " +
			"AIBOXD_DNS supplies them, and with neither the host's resolver is consulted. " +
			"systemd-resolved's stub, 127.0.0.53, is refused in every position: it answers " +
			"only on lo, and a sandbox network namespace has its own lo, so a guest handed " +
			"that address has no DNS at all.")}
}

// RealBackendSection is `run`'s extended reference block: where the rationale
// that OPTIONS lines no longer carry lives.
func RealBackendSection() Section {
	return Section{Header: "REAL BACKEND", Lines: cliui.WrapParagraph(
		"-backend=real refuses to start unless -chroot-base and -cache-dir are set and " +
			"every asset path exists: -jailer, -firecracker, -kernel and -rootfs, each " +
			"resolved against -" + assetsDirFlag + " (default " + installedAssetsDir + ") " +
			"rather than the working directory, so a service unit may start in any " +
			"directory. Serving the API (-http) needs a token from -auth-token, " +
			"AIBOXD_AUTH_TOKEN or the config file; with none of them the daemon " +
			"generates one, writes it mode 0600 to " + DefaultTokenPath() + ", and " +
			"prints that path, never the value. An explicitly empty -auth-token is " +
			"refused rather than generated over. The fake backend needs none of this, " +
			"which is why it is the default and what `make conformance` exercises.")}
}
