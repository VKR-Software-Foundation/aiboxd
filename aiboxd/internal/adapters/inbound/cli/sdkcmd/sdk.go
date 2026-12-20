package sdkcmd

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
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
func LatestCmd(args []string, stdout, stderr io.Writer) int {
	fs := options.NewFlagSet()
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "directory holding package.json and package-lock.json; found by search when empty")
	registry := fs.String("registry", sdkRegistryURL, "registry packument URL")
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")

	if err := fs.Parse(args); err != nil {
		return options.UsageError(stderr, "sdk latest", err.Error())
	}
	if fs.NArg() > 0 {
		return options.UsageError(stderr, "sdk latest", fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	if help {
		fmt.Fprint(stdout, latestUsage())
		return options.ExitOK
	}

	root := *dir
	if root == "" {
		found, err := findConformanceDir()
		if err != nil {
			fmt.Fprintf(stdout, "range   (unknown - %v)\n", err)
			fmt.Fprintln(stdout, "locked  (unknown)")
			fmt.Fprintf(stdout, "latest  (unknown)\n\n")
			fmt.Fprintf(stdout, "VERDICT: unknown - run this from the repository, or pass -dir\n")
			return options.ExitOK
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
		return options.ExitOK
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
	return options.ExitOK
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
