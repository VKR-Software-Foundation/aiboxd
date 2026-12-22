package assets

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/outbound/host/assets/cli"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// cmdClean removes what fetch PRODUCED and keeps the root. It does not touch
// the daemon's operator directories (-chroot-base, -cache-dir): they are not
// assets and are not this tool's to delete.
//
// Two modes, because "throw it away" is two different questions:
//
//   - default: remove the derived outputs only — the five plan paths. The
//     downloaded input archives are KEPT, so the next fetch extracts and
//     carves from identical local bytes instead of re-downloading 1 GiB.
//     This is the useful default: it exercises the pipeline without the network.
//   - -all: also remove the downloaded archives. The next fetch then needs
//     network access.
//
// Every removal is reported as one line with its path, and the summary counts
// what was ACTUALLY on disk (not what the plan expects), so a clean that
// silently left a gigabyte behind cannot report success.
func cmdClean(dir string, args []string, stdout, stderr io.Writer) int {
	fs, help, code := cli.ParseVerb("clean", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, cli.VerbUsage("clean"))
		return cli.ExitOK
	}
	if refuseArch(stderr) {
		return 1
	}
	// Read AFTER Parse, so -all means what the command line said rather than
	// what the registration defaults to.
	all := cli.BoolValue(fs, "all")

	// The five derived paths are removed as PATHS, never as whole directories:
	// firecracker-<major.minor>/ also holds the input .tgz, so removing the tree would
	// delete an input and make `-all` indistinguishable from the default.
	removedDerived := removeEach(derivedPaths(dir), stdout, stderr)
	if removedDerived < 0 {
		return 1
	}

	archives := fetch.InputArchives(dir)
	removedArchives := 0
	keptArchives := countPresent(archives)
	if all {
		if n := removeEach(archives, stdout, stderr); n < 0 {
			return 1
		} else {
			removedArchives = n
		}
		keptArchives = 0
	}

	// Prune the per-version directories the removals emptied, but never a
	// directory that still holds something (a kept archive, an operator's
	// stray SHA256SUMS). Removing them wholesale is what dropped the archive.
	for _, d := range assetDirs(dir) {
		os.Remove(d)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(stderr, "FAILED: keep %s: %v\n", dir, err)
		return 1
	}
	fmt.Fprintln(stdout, cleanSummary(removedDerived, removedArchives, keptArchives))
	return 0
}

// removeEach removes every existing path and prints one line for each, returning
// how many were printed. A path that does not exist is not reported: clean
// describes what it removed, not what it hoped to remove. -1 is a failure,
// already printed.
func removeEach(paths []string, stdout, stderr io.Writer) int {
	n := 0
	for _, p := range paths {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			fmt.Fprintf(stderr, "FAILED: remove %s: %v\n", p, err)
			return -1
		}
		fmt.Fprintf(stdout, "removed %s\n", p)
		n++
	}
	return n
}

// countPresent is how many of paths exist.
func countPresent(paths []string) int {
	n := 0
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			n++
		}
	}
	return n
}

// cleanSummary is the one-line account of the two modes, with the plural
// handled so the counts read as English.
func cleanSummary(derived, removedArchives, keptArchives int) string {
	s := fmt.Sprintf("removed %d derived %s", derived, plural(derived, "asset", "assets"))
	if keptArchives > 0 {
		return s + fmt.Sprintf("; kept %d input %s (use -all to remove them)",
			keptArchives, plural(keptArchives, "archive", "archives"))
	}
	if removedArchives > 0 {
		return s + fmt.Sprintf(" and %d input %s; the next fetch requires network",
			removedArchives, plural(removedArchives, "archive", "archives"))
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// assetDirs is the per-version directories clean removes wholesale.
func assetDirs(dir string) []string {
	return []string{
		filepath.Join(dir, fetch.FirecrackerDirName()),
		filepath.Join(dir, "kata", "root"),
	}
}

// derivedPaths is the five outputs fetch produces, taken from the plan so clean
// and fetch cannot disagree about the tree.
func derivedPaths(dir string) []string {
	plan := fetch.Plan(dir)
	paths := make([]string, len(plan))
	for i, a := range plan {
		paths[i] = a.Path
	}
	return paths
}
