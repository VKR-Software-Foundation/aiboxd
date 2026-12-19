package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"aiboxd/internal/cliui"
)

// This file is `aiboxd sdk latest`: the dependency pin's reporting half.
//
// WHY IT IS IN THE BINARY. The pin is `@vercel/sandbox`'s RANGE in
// conformance/package.json and its RESOLVED version in
// conformance/package-lock.json. Answering "is the lockfile behind?" used to take
// node and a `-e` script; an operator with the binary and neither node nor npm is
// still an operator, so the answer is a subcommand.
//
// WHAT IT READS, and nothing else: the two JSON files. It does not run npm, does
// not read node_modules and writes nothing. The registry is queried once, with a
// timeout, and a failure there is INFORMATION rather than an error — see the
// exit codes below.
//
// EXIT CODES. This command reports; it does not judge the world for you. "up to
// date", "behind" and "unknown" (offline, timeout, no lockfile entry) are all
// 0, because a CI note that goes red the day upstream publishes would be turned
// off rather than read. Only a bad flag is 2, and that is the daemon's usage code.
const (
	// sdkRegistryURL is the registry's packument for the package. The
	// abbreviated ("install-v1") media type is the small one: it carries
	// dist-tags, which is all this command needs.
	sdkRegistryURL = "https://registry.npmjs.org/@vercel%2Fsandbox"

	// sdkPackageName is the dependency key, in one constant so the JSON paths
	// below and the error text cannot name different packages.
	sdkPackageName = "@vercel/sandbox"

	// sdkRegistryTimeout bounds the one request. Without it a blackholed proxy
	// hangs the command forever, which is indistinguishable from a broken build.
	sdkRegistryTimeout = 10 * time.Second
)

// sdkPackument is the only part of the registry response this command reads.
type sdkPackument struct {
	DistTags map[string]string `json:"dist-tags"`
}

// sdkLockfile is the subset of package-lock.json the resolved version lives in.
type sdkLockfile struct {
	Packages map[string]struct {
		Version string `json:"version"`
	} `json:"packages"`
}

// sdkPackageJSON is the subset of package.json the RANGE lives in.
type sdkPackageJSON struct {
	Dependencies map[string]string `json:"dependencies"`
}

// sdkLatestCmd is `aiboxd sdk latest`.
//
// The directory search is the default rather than a hardcoded "./conformance":
// the command is as often run from the repo root as from the conformance dir, and
// a path that only worked from one of them would produce a confident "unknown"
// from the other. -dir overrides the search when the caller already knows.
func sdkLatestCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet()
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "directory holding package.json and package-lock.json; found by search when empty")
	registry := fs.String("registry", sdkRegistryURL, "registry packument URL")
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")

	if err := fs.Parse(args); err != nil {
		return usageError(stderr, "sdk latest", err.Error())
	}
	if fs.NArg() > 0 {
		return usageError(stderr, "sdk latest", fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	if help {
		fmt.Fprint(stdout, sdkLatestUsage())
		return exitOK
	}

	root := *dir
	if root == "" {
		found, err := findConformanceDir()
		if err != nil {
			fmt.Fprintf(stdout, "range   (unknown - %v)\n", err)
			fmt.Fprintln(stdout, "locked  (unknown)")
			fmt.Fprintf(stdout, "latest  (unknown)\n\n")
			fmt.Fprintf(stdout, "VERDICT: unknown - run this from the repository, or pass -dir\n")
			return exitOK
		}
		root = found
	}

	pkgPath := filepath.Join(root, "package.json")
	lockPath := filepath.Join(root, "package-lock.json")

	rangeSpec, rangeOK := sdkRange(pkgPath)
	fmt.Fprintf(stdout, "range   %s\n", orPlaceholder(rangeOK, rangeSpec, "(not declared in package.json)"))

	resolved, resolvedOK := sdkResolved(lockPath)
	fmt.Fprintf(stdout, "locked  %s\n", orPlaceholder(resolvedOK, resolved, "(not in package-lock.json)"))

	latest, err := fetchSDKLatest(*registry)
	if err != nil {
		fmt.Fprintf(stdout, "latest  (unknown - %v)\n\n", err)
		fmt.Fprintf(stdout, "VERDICT: unknown - could not reach %s\n", *registry)
		fmt.Fprintln(stdout, "         not a failure: no network, proxy or timeout. Retry when online.")
		return exitOK
	}
	fmt.Fprintf(stdout, "latest  %s  (registry dist-tags.latest)\n\n", latest)

	switch {
	case !resolvedOK:
		fmt.Fprintln(stdout, "VERDICT: cannot compare - package-lock.json has no "+sdkPackageName+" entry; run npm install")
	case resolved == latest:
		fmt.Fprintf(stdout, "VERDICT: up to date - the lockfile is on %s, the current latest\n", latest)
	default:
		fmt.Fprintf(stdout, "VERDICT: behind - the lockfile is on %s, the registry latest is %s\n", resolved, latest)
		fmt.Fprintln(stdout, "         to move: cd conformance && npm install, then commit package-lock.json")
	}
	return exitOK
}

// orPlaceholder renders a value that may be absent with the reason it is absent.
func orPlaceholder(ok bool, value, placeholder string) string {
	if !ok {
		return placeholder
	}
	return value
}

// sdkRange reads the pin's RANGE from package.json. A missing file or a missing
// dependency is (false, "") rather than an error: the caller says so on the line
// the reader is already looking at.
func sdkRange(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var pkg sdkPackageJSON
	if err := json.Unmarshal(b, &pkg); err != nil {
		return "", false
	}
	v, ok := pkg.Dependencies[sdkPackageName]
	return v, ok && v != ""
}

// sdkResolved reads the RESOLVED version from package-lock.json — the version
// npm ci actually installs, not the range.
func sdkResolved(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var lock sdkLockfile
	if err := json.Unmarshal(b, &lock); err != nil {
		return "", false
	}
	entry, ok := lock.Packages["node_modules/"+sdkPackageName]
	return entry.Version, ok && entry.Version != ""
}

// fetchSDKLatest asks the registry for dist-tags.latest, with a timeout.
func fetchSDKLatest(registry string) (string, error) {
	client := &http.Client{Timeout: sdkRegistryTimeout}
	req, err := http.NewRequest(http.MethodGet, registry, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("accept", "application/vnd.npm.install-v1+json")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	var pack sdkPackument
	if err := json.NewDecoder(resp.Body).Decode(&pack); err != nil {
		return "", fmt.Errorf("registry response is not JSON: %w", err)
	}
	latest := pack.DistTags["latest"]
	if latest == "" {
		return "", fmt.Errorf("registry response has no dist-tags.latest")
	}
	return latest, nil
}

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
	return fileExists(filepath.Join(dir, "package.json")) &&
		fileExists(filepath.Join(dir, "package-lock.json"))
}

// findRepoRoot walks up to the OUTERMOST directory holding .git, falling back to
// the nearest go.mod. The outermost `.git` is the repository as an operator means
// it — the tree holding `aiboxd/` and `conformance/` — while the nearest go.mod is
// the module, one level in.
func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	gitRoot := ""
	moduleRoot := ""
	for {
		if gitRoot == "" && fileExists(filepath.Join(dir, ".git")) {
			gitRoot = dir
		}
		if moduleRoot == "" && fileExists(filepath.Join(dir, "go.mod")) {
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

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// sdkLatestUsage is `aiboxd sdk latest -h`.
func sdkLatestUsage() string {
	fs := newFlagSet()
	fs.SetOutput(io.Discard)
	fs.String("dir", "", "directory holding package.json and package-lock.json; found by search when empty")
	fs.String("registry", sdkRegistryURL, "registry packument URL")
	return plainCommandPage("sdk latest",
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
	sdkVerbs["latest"] = sdkLatestCmd
}

// sdkVerbOrder is the order the group page lists them in.
var sdkVerbOrder = []string{"latest"}

// sdkGroupUsage is `aiboxd sdk help`: the group's page.
func sdkGroupUsage() string {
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
func sdkCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, sdkGroupUsage())
		return exitOK
	}
	verb := args[0]
	run, ok := sdkVerbs[verb]
	if !ok {
		fmt.Fprintf(stderr, "aiboxd: no such sdk verb %q\n\n", verb)
		fmt.Fprint(stderr, sdkGroupUsage())
		return exitUsage
	}
	return run(args[1:], stdout, stderr)
}
