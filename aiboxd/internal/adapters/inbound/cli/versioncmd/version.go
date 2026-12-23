package versioncmd

import (
	"fmt"
	"io"
	"runtime"
	"runtime/debug"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is `aiboxd version`.
//
// It reports three things a bug report needs and one it does not: the version of
// THIS binary, the Go toolchain that built it (a bad answer is often a compiler or
// stdlib difference), the VCS revision from the build info, and the PINNED asset
// versions.
//
// It takes no -config and reads no file. A broken config must not be able to stop a
// bug being reported, and `version` must work on a host where nothing else does.

// Version is the binary's own version. It is a var so a release build can set
// it with `-ldflags -X aiboxd/internal/adapters/inbound/cli/versioncmd.Version=<version>`
// (the Makefile's LDFLAGS does this); a plain `go build` or `go run` sees this
// fallback.
var Version = "0.1.0"

// The pinned asset versions, duplicated from the assets package's constants.
//
// STILL DUPLICATED, though the reason changed. It used to be unavoidable: the
// installer was package main and could not be imported. It is an importable
// package now, so this is a choice rather than a constraint — and the choice is
// to keep it, because importing the installer here would pull its whole
// dependency surface into the daemon for two strings. TestAssetVersionsMatchTheInstaller
// pins them together.
const (
	FirecrackerVersion = "1.17.0"
	KataVersion        = "4.4.0"

	firecrackerPin = "firecracker=" + FirecrackerVersion
	kataPin        = "kata=" + KataVersion
)

func VersionUsage() string {
	return options.ManualPage(
		options.Section{Header: "NAME", Lines: []string{"  aiboxd version - print the build and pinned asset versions"}},
		options.Section{Header: "SYNOPSIS", Lines: []string{"  aiboxd version"}},
		options.Section{Header: "DESCRIPTION", Lines: ui.WrapParagraph(
			"Print the binary's version, the Go toolchain that built it, its VCS revision " +
				"when the build has one, and the pinned Firecracker and Kata versions. " +
				"Reads no config: a version report must work where nothing else does.")},
		options.Section{Header: "EXIT STATUS", Lines: options.ExitStatusLines()},
		options.Section{Header: "EXAMPLES", Lines: []string{"  aiboxd version"}},
		options.Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

func VersionCmd(args []string, stdout, stderr io.Writer) int {
	// `version` takes no flags, but an unknown one is still a usage error rather
	// than something to ignore: `aiboxd version -config x` is somebody
	// believing version reads the config.
	fs := options.NewFlagSet()
	if err := fs.Parse(args); err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}
	if fs.NArg() > 0 {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf("unexpected argument %q; version takes none",
			fs.Arg(0))))
	}

	fmt.Fprintf(stdout, "aiboxd %s\n", Version)
	fmt.Fprintf(stdout, "go %s (built by %s)\n", GoVersion(), runtime.Compiler)

	if rev := vcsRevision(); rev != "" {
		fmt.Fprintf(stdout, "vcs revision %s%s\n", rev, dirtySuffix())
	} else {
		fmt.Fprintf(stdout, "vcs revision (none: built without -buildvcs or not in a working tree)\n")
	}

	fmt.Fprintf(stdout, "firecracker: %s\n", FirecrackerVersion)
	fmt.Fprintf(stdout, "kata: %s\n", KataVersion)
	fmt.Fprintf(stdout, "assets: %s %s\n", firecrackerPin, kataPin)
	return options.ExitOK
}

// GoVersion is runtime.Version() with the toolchain's "go" prefix kept.
func GoVersion() string { return runtime.Version() }

// vcsRevision reads the revision from the build info.
func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}

// dirtySuffix marks a build from a modified working tree.
func dirtySuffix() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.modified" && s.Value == "true" {
			return " (dirty: built from a modified working tree)"
		}
	}
	return ""
}
