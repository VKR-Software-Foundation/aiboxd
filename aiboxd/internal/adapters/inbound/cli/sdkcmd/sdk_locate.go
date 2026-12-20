package sdkcmd

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is the SEARCH for the pin's files: which directory holds
// conformance/package.json and its lockfile.
//
// It is separate from sdk.go (the subcommand and its registry query) because the
// search is a filesystem walk with a documented down-then-up order, and a reader
// asking "how does it find the lockfile" should not scroll past the HTTP client.

// findConformanceDir locates the directory holding package.json and
// package-lock.json.
//
// THE SEARCH IS DOWN-THEN-UP, because the files live in a SUBDIRECTORY of the
// repository (`conformance/`), not on the path above it. Walking only upward from
// the repo root never reaches them, which produced a confident "unknown" from the
// one directory an operator most often runs this in.
//
// So: at each directory from the working directory to the root, first try
// <dir>/conformance (the layout this repository has), then <dir> itself (the case
// where the caller is already inside conformance or passed such a directory).
// Both files are required: a bare package.json matches any node project, and the
// answer would be about the wrong package.
func findConformanceDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	start := dir
	for {
		for _, cand := range []string{dir, filepath.Join(dir, "conformance")} {
			if hasSDKFiles(cand) {
				return cand, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no conformance/package.json above or beside %s", start)
		}
		dir = parent
	}
}

// hasSDKFiles reports whether dir holds both files this command reads.
func hasSDKFiles(dir string) bool {
	return FileExists(filepath.Join(dir, "package.json")) &&
		FileExists(filepath.Join(dir, "package-lock.json"))
}

// findRepoRoot walks up to the OUTERMOST directory holding .git, falling back to
// the nearest go.mod. The outermost `.git` is the repository as an operator means
// it — the tree holding `aiboxd/` and `conformance/` — while the nearest go.mod is
// the module, one level in.
func FindRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	gitRoot := ""
	moduleRoot := ""
	for {
		if gitRoot == "" && FileExists(filepath.Join(dir, ".git")) {
			gitRoot = dir
		}
		if moduleRoot == "" && FileExists(filepath.Join(dir, "go.mod")) {
			moduleRoot = dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if gitRoot != "" {
		return gitRoot, nil
	}
	if moduleRoot != "" {
		return moduleRoot, nil
	}
	return "", fmt.Errorf("no .git or go.mod above the working directory")
}

func FileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// sdkLatestUsage is `aiboxd sdk latest -h`.
func latestUsage() string {
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	fs.String("dir", "", "directory holding package.json and package-lock.json; found by search when empty")
	fs.String("registry", sdkRegistryURL, "registry packument URL")
	return options.PlainCommandPage("sdk latest",
		"Report the @vercel/sandbox pin range, the lockfile-resolved version and the registry's latest.",
		fs, []string{
			"  aiboxd sdk latest",
			"  aiboxd sdk latest -dir conformance",
		})
}

// sdkVerbs is the group's table: a name and the body. There is one verb today,
// and the table is what makes a second one a row rather than an edit to dispatch.
//
// The bodies are assigned in init() for the reason assetscmd's table states: a
// function value inside a package-level literal creates an initialization cycle
// as soon as the function transitively reads this package's own tables (the
// usage text does, through `commands`).
var sdkVerbs = map[string]func([]string, io.Writer, io.Writer) int{}

func init() {
	sdkVerbs["latest"] = LatestCmd
}

// sdkVerbOrder is the order the group page lists them in.
var sdkVerbOrder = []string{"latest"}

// GroupUsage is `aiboxd sdk help`: the group's page.
func GroupUsage() string {
	labels := make([]string, 0, len(sdkVerbOrder))
	descs := make([]string, 0, len(sdkVerbOrder))
	for _, name := range sdkVerbOrder {
		labels = append(labels, name)
		descs = append(descs, "report the pin range, the lockfile version and the registry latest")
	}
	return cliui.ManualPage(
		cliui.Section{Header: "NAME", Lines: []string{
			"  aiboxd sdk - report on the pinned @vercel/sandbox dependency",
		}},
		cliui.Section{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd sdk VERB [OPTIONS]",
		}},
		cliui.Section{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Report on the @vercel/sandbox pin the conformance guest is written against. The " +
				"range lives in conformance/package.json, the version npm ci installs lives in " +
				"conformance/package-lock.json, and latest is the registry's dist-tags.latest. " +
				"Nothing here installs or updates anything: it reports, and every informational " +
				"result is exit 0.")},
		cliui.Section{Header: "COMMANDS", Lines: cliui.Columns(labels, descs)},
		cliui.Section{Header: "EXIT STATUS", Lines: cliui.ExitStatusLines()},
		cliui.Section{Header: "EXAMPLES", Lines: []string{
			"  aiboxd sdk latest",
			"  aiboxd sdk latest -dir conformance",
		}},
		cliui.Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

// sdkCmd is `aiboxd sdk`: the group's entry in the dispatch table.
//
// The -h policy is the sandbox group's: help wins, but only after the flags
// beside it are parsed, so `aiboxd sdk latest -h -registry=xx` prints the page and
// `aiboxd sdk latest -nonesuch` is a usage error.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, GroupUsage())
		return options.ExitOK
	}
	verb := args[0]
	run, ok := sdkVerbs[verb]
	if !ok {
		fmt.Fprintf(stderr, "aiboxd: no such sdk verb %q\n\n", verb)
		fmt.Fprint(stderr, GroupUsage())
		return options.ExitUsage
	}
	return run(args[1:], stdout, stderr)
}
