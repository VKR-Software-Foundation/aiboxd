package main

import (
	"fmt"
	"io"
	"runtime"
	"runtime/debug"

	"aiboxd/internal/cliui"
)

// This file is `aiboxd version`.
//
// It reports three things a bug report needs and one it does not: the version of
// THIS binary, the Go toolchain that built it (a bad answer is often a compiler or
// stdlib difference), the VCS revision from the build info, and the PINNED asset
// versions. The pins are the point: "kata 4.4.0" without the upstream release
// number is a guess about 1 GiB of downloaded artifacts.
//
// It takes no -config and reads no file. A broken config must not be able to stop a
// bug being reported, and `version` must work on a host where nothing else does.

// version is the binary's own version. It is a constant rather than a linker flag
// because nothing in this build sets one; when a release process adds -X, this
// remains the fallback a `go build` and a `go run` see.
const version = "0.1.0"

// The pinned asset versions, duplicated from internal/assetscmd's constants.
//
// STILL DUPLICATED, though the reason changed. It used to be unavoidable: the
// installer was package main and could not be imported. It is an importable
// package now, so this is a choice rather than a constraint — and the choice is
// to keep it, because importing the installer here would pull its whole
// dependency surface (the registry client, the zstd decoder, the partition
// parser) into the daemon for two strings. The drift is what has to not happen:
// firecrackerVersion and kataVersion below are the SAME literals the installer's
// SHA pins are attached to, and TestAssetVersionsMatchTheInstaller pins them
// together, so a mismatch is caught before it is visible as a 404 from an
// upstream mirror.
const (
	firecrackerVersion = "1.17.0"
	kataVersion        = "4.4.0"

	// firecrackerPin and kataPin are the same pins the installer verifies, in the
	// `version` output's own compact form. They exist so TestVersionPrintsEachPinOnce
	// can assert the output names each pin exactly once, from one source.
	firecrackerPin = "firecracker=" + firecrackerVersion
	kataPin        = "kata=" + kataVersion
)

func versionUsage() string {
	return manualPage(
		section{Header: "NAME", Lines: []string{"  aiboxd version - print the build and pinned asset versions"}},
		section{Header: "SYNOPSIS", Lines: []string{"  aiboxd version"}},
		section{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Print the binary's version, the Go toolchain that built it, its VCS revision " +
				"when the build has one, and the pinned Firecracker and Kata versions. " +
				"Reads no config: a version report must work where nothing else does.")},
		section{Header: "EXIT STATUS", Lines: exitStatusLines()},
		section{Header: "EXAMPLES", Lines: []string{"  aiboxd version"}},
		section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

func versionCmd(args []string, stdout, stderr io.Writer) int {
	// `version` takes no flags, but an unknown one is still a usage error rather
	// than something to ignore: `aiboxd version -config x` is somebody
	// believing version reads the config, and silently ignoring it would leave
	// that belief intact.
	fs := newFlagSet()
	if err := fs.Parse(args); err != nil {
		return exitFor(stderr, usageErr(err))
	}
	if fs.NArg() > 0 {
		return exitFor(stderr, usageErr(fmt.Errorf("unexpected argument %q; version takes none",
			fs.Arg(0))))
	}

	fmt.Fprintf(stdout, "aiboxd %s\n", version)
	fmt.Fprintf(stdout, "go %s (built by %s)\n", goVersion(), runtime.Compiler)

	if rev := vcsRevision(); rev != "" {
		fmt.Fprintf(stdout, "vcs revision %s%s\n", rev, dirtySuffix())
	} else {
		fmt.Fprintf(stdout, "vcs revision (none: built without -buildvcs or not in a working tree)\n")
	}

	fmt.Fprintf(stdout, "firecracker: %s\n", firecrackerVersion)
	fmt.Fprintf(stdout, "kata: %s\n", kataVersion)
	fmt.Fprintf(stdout, "assets: %s %s\n", firecrackerPin, kataPin)
	return exitOK
}

// goVersion is runtime.Version() with the toolchain's "go" prefix kept, so the
// "go go1.27.5" the caller prints reads as the one fact it is. It is a function so a
// test compares against the same expression the binary uses rather than a literal.
func goVersion() string { return runtime.Version() }

// vcsRevision reads the revision from the build info. A `go build` inside a git
// working tree stamps it; `go test` and a tarball do not, and that absence is
// reported rather than guessed.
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

// dirtySuffix marks a build from a modified working tree. It matters for the exact
// failure this command is used to diagnose: "it works on my machine" is usually a
// binary that was not built from the committed revision.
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
