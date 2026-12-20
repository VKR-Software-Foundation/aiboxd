package cli

import (
	"flag"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file renders the AIBOXD-SPECIFIC half of every help text the binary
// prints. The layout itself — the man-page frame, the fixed description column,
// the wrap column, the metavariable derivation, the per-command page — is
// internal/cliui, shared with cmd/assets so the two binaries cannot print two
// different shapes of the same document.
//
// What stays here is everything only this binary knows: which flags the real
// backend's preflight refuses to start without, what a flag's resolved default is
// when its registration has none, the REAL BACKEND and DNS prose, the examples an
// operator should copy, and the command table's wording.
//
// THE SINGLE SOURCE OF TRUTH FOR A FLAG IS ITS `flag` REGISTRATION. Its name, its
// value type (which decides the metavariable), its default (flag.DefValue) and its
// terse Usage all live there, and cliui only lays them out. Requiredness is the one
// fact registration cannot carry — it is decided by the real backend's preflight
// at run time — so it is DERIVED from that preflight rather than written down a
// second time.

// section is one titled block of this binary's manual pages. It is an alias so
// the sections below read as they always have; the type itself is cliui's,
// because it crosses the package line.
type section = cliui.Section

// manualPage renders sections as a man page's body. It is cliui's renderer; the
// wrapper exists so this file reads as one page and does not repeat the package
// qualifier in every section list.
func manualPage(sections ...section) string {
	return cliui.ManualPage(sections...)
}

// rootSections is the top-level manual page: NAME, SYNOPSIS and DESCRIPTION first,
// then the command list, then the flags split into the ones the ROOT consumes and
// the ones `run` consumes.
func rootSections(root, runSet *flag.FlagSet) []section {
	var cmdLabels, cmdDescs []string
	for _, name := range sortedCommandNames() {
		cmdLabels = append(cmdLabels, name)
		cmdDescs = append(cmdDescs, commands[name].summary)
	}
	cmdLabels = append(cmdLabels, "help")
	cmdDescs = append(cmdDescs, "print this page, or one command's page")

	return []section{
		{Header: "NAME", Lines: []string{"  aiboxd - Firecracker/Kata sandbox daemon for the Vercel Sandbox API"}},
		{Header: "SYNOPSIS", Lines: []string{"  aiboxd [GLOBAL OPTIONS] COMMAND [OPTIONS]"}},
		{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(options.RootSummary)},
		{Header: "COMMANDS", Lines: cliui.Columns(cmdLabels, cmdDescs)},
		cliui.OptionsSection("GLOBAL OPTIONS", cliui.OptionEntries(root, nil)),
		cliui.OptionsSection("RUN OPTIONS", cliui.OptionEntries(runSet, requiredFlagNames)),
		{Header: "EXIT STATUS", Lines: exitStatusLines()},
		{Header: "EXAMPLES", Lines: rootExamples()},
		{Header: "SEE ALSO", Lines: []string{"  aiboxd(8), ip-netns(8), systemd.service(5)"}},
	}
}

// requiredFlagNames is the set of flags the real backend's preflight refuses to
// start without, derived from that preflight rather than restated: the flags it
// names are exactly the ones an OPTIONS line must mark "(required)".
func requiredFlagNames(name string) bool {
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
// options, not from the flag registration: a registration-time DefValue would
// mark every one of them required.
func requiredFlags() map[string]bool {
	required := map[string]bool{options.AuthTokenFlagName(): true}
	o := newFlagSetOptions()
	if err := o.ResolveDefaultAssets(); err != nil {
		return required
	}
	for _, name := range []string{"jailer", "firecracker", "kernel", "rootfs"} {
		if !assetsResolve(name, o) {
			required[name] = true
		}
	}
	for _, name := range []string{"chroot-base", "cache-dir"} {
		if flagDefault(name) == "" {
			required[name] = true
		}
	}
	return required
}

// assetsResolve reports whether the asset flag has a usable default — that is,
// whether the resolved options hold a non-empty path for it.
func assetsResolve(name string, o *options.Options) bool {
	for _, a := range []struct {
		name string
		v    string
	}{
		{"jailer", o.JailerPath()},
		{"firecracker", o.FirecrackerPath()},
		{"kernel", o.KernelPath()},
		{"rootfs", o.RootFSPath()},
	} {
		if a.name == name {
			return a.v != ""
		}
	}
	return false
}

// flagDefault is one flag's registered default, or "" for no such flag.
func flagDefault(name string) string {
	for _, f := range flagList() {
		if f.Name == name {
			return f.DefValue
		}
	}
	return ""
}

// flagList is `run`'s flags, so requiredness can be decided from the
// registration (the default) rather than from a second list of names.
func flagList() []*flag.Flag {
	fs := newFlagSet()
	options.RegisterFlags(fs)
	var out []*flag.Flag
	fs.VisitAll(func(f *flag.Flag) { out = append(out, f) })
	return out
}

// newFlagSetOptions is the options a flag set registered by registerFlags parsed,
// used to ask the real backend which paths it needs.
func newFlagSetOptions() *options.Options {
	return options.RegisterFlags(newFlagSet())
}

// exitStatusLines is the EXIT STATUS block. It is cliui's, shared with
// cmd/assets: the two binaries' codes mean the same three things, and one text
// cannot drift from the other.
func exitStatusLines() []string {
	return cliui.ExitStatusLines()
}

// rootExamples orders the examples by what a NEW operator can run: the fake
// backend first, because -backend=real refuses to start without -chroot-base and
// -cache-dir and a fresh host has neither. The real-backend invocation comes last.
func rootExamples() []string {
	return []string{
		"  aiboxd run -backend=fake",
		"  aiboxd -config /etc/aiboxd/config.toml run",
		"  aiboxd status",
		"  aiboxd status --quiet",
		"  aiboxd run -backend=real -chroot-base=/var/lib/aiboxd -cache-dir=/var/cache/aiboxd",
	}
}

// renderRootHelp is the binary's own manual page.
func renderRootHelp(root, runSet *flag.FlagSet) string {
	return manualPage(rootSections(root, runSet)...)
}

// commandPage is `<cmd> -h`: the command's own page, rendered by cliui. The
// flags it carries are exactly the ones THAT command parses, so `run -h` is not
// the root's manual wearing a command's name; the examples are this command's
// own, because what a real invocation looks like is the one thing the shared
// renderer cannot know.
//
// `run` and `status` take no operand, so their SYNOPSIS says so by ending at
// [OPTIONS]: a command that names its own operand passes it at the call site.
func commandPage(cmd, description string, fs *flag.FlagSet, extra, tail []section) string {
	return cliui.CommandPageWithExitStatus("aiboxd", "aiboxd ", cmd, description, fs,
		requiredFlagNames, "RUN OPTIONS", extra, tail, exitStatusLines(), commandExamples(cmd),
		[]string{"  aiboxd(8)"}, "")
}

// plainCommandPage is commandPage for a command whose flags are not the daemon's
// RUN OPTIONS: `install`, `uninstall` and `sdk latest` read a flag set of their
// own, so their block is OPTIONS. Reusing commandPage would head that block "RUN
// OPTIONS", which documents a section the command does not have.
func plainCommandPage(cmd, description string, fs *flag.FlagSet, examples []string) string {
	return cliui.CommandPage("aiboxd", "aiboxd ", cmd, description, fs,
		requiredFlagNames, "OPTIONS", nil, nil, examples,
		[]string{"  aiboxd(8)"})
}

// commandExamples is a command's EXAMPLES block. The fake backend leads for
// `run`, for the same reason the root page leads with it: -backend=real refuses
// to start without -chroot-base and -cache-dir, and a fresh host has neither.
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

// dnsSection is `run`'s reference block for -dns: the environment fallback and
// the stub refusal are facts an OPTIONS phrase cannot carry.
func dnsSection() section {
	return section{Header: "DNS", Lines: cliui.WrapParagraph(
		"-dns takes the upstream nameservers the guest should use; with the flag unset " +
			"AIBOXD_DNS supplies them, and with neither the host's resolver is consulted. " +
			"systemd-resolved's stub, 127.0.0.53, is refused in every position: it answers " +
			"only on lo, and a sandbox network namespace has its own lo, so a guest handed " +
			"that address has no DNS at all.")}
}

// realBackendSection is `run`'s extended reference block. It is where the
// rationale that OPTIONS lines no longer carry lives: an OPTIONS line is a
// phrase, and a phrase cannot explain an asset root or a token file.
func realBackendSection() section {
	return section{Header: "REAL BACKEND", Lines: cliui.WrapParagraph(
		"-backend=real refuses to start unless -chroot-base and -cache-dir are set and " +
			"every asset path exists: -jailer, -firecracker, -kernel and -rootfs, each " +
			"resolved against -" + options.AssetsDirFlagName() + " (default " + options.InstalledAssetsDir() + ") " +
			"rather than the working directory, so a service unit may start in any " +
			"directory. Serving the API (-http) needs a token from -auth-token, " +
			"AIBOXD_AUTH_TOKEN or the config file; with none of them the daemon " +
			"generates one, writes it mode 0600 to " + options.DefaultTokenPath() + ", and " +
			"prints that path, never the value. An explicitly empty -auth-token is " +
			"refused rather than generated over. The fake backend needs none of this, " +
			"which is why it is the default and what `make conformance` exercises.")}
}

// runFlagSet is `run`'s own flag set, as the binary builds it. It is the ONE
// place `run`'s page takes its settings from.
func runFlagSet() *flag.FlagSet {
	fs := newFlagSet()
	options.RegisterFlags(fs)
	return fs
}

// helpWrapColumn is cliui's wrap column, under the name the man-page tests use.
// The VALUE is the shared renderer's, not a second constant: two copies of the
// number are two ways for a page to be wrapped at a different width.
const helpWrapColumn = cliui.WrapColumn
