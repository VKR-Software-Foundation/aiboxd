package gates

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/internal/tools/devgate/gates/proc"
)

// ConformanceToken is the throwaway bearer token the harness hands to both the
// daemon it starts and the SDK driver that calls it. It is a literal, not a
// secret: it only ever protects a 127.0.0.1 listener that lives for the length of
// this run, and Makefile:140 assigns exactly this string.
const ConformanceToken = "conformance-local-token-not-a-secret"

// ConformanceDNS is the nameserver the harness writes into the config. The fake
// backend never resolves anything, so the value only has to be a well-formed
// upstream address rather than one of this host's; TEST-NET-1 documents that.
const ConformanceDNS = "192.0.2.53"

// NodeMin is the engines.node floor of @vercel/sandbox 5.4.0 (Makefile:20).
const NodeMin = "22.19.0"

// ConformanceOptions is the inputs one `aiboxd dev conformance` run needs.
type ConformanceOptions struct {
	Go      string
	Node    string
	Npm     string
	Ldflags string
	// Root is the repository root; DirAiboxd and DirConformance resolve against it.
	Root           string
	DirAiboxd      string
	DirConformance string
	// TempBase is $TMPDIR, where the run's temp directory is created.
	TempBase string
}

// ConfigTOML is the config file the harness writes, byte for byte.
//
// It is a formatting function rather than three Fprintf calls at the call site
// for the same reason ConformanceToken is a constant: the exact bytes are the
// contract with the daemon, and Makefile:162 prints them with one printf whose
// shape a reviewer can compare against this function line by line.
func ConfigTOML(port int, logPath string) string {
	return fmt.Sprintf("backend = \"fake\"\nhttp = \"127.0.0.1:%d\"\ndns = [\"%s\"]\n\n[log]\nfile = \"%s\"\n",
		port, ConformanceDNS, logPath)
}

// freePort is the port seam: a test that must serve on a known port replaces it.
var freePort = proc.FreePort

// SetFreePort rewires FreePort and returns a restore function a test defers
// with `defer SetFreePort(fn)()`.
func SetFreePort(fn func() (int, error)) func() {
	prev := freePort
	freePort = fn
	return func() { freePort = prev }
}

// FreePort asks the kernel for an unused loopback port, having closed it.
func FreePort() (int, error) { return proc.FreePort() }

// ConformanceURL is the base URL a daemon on port answers.
func ConformanceURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d", port) }

// SandboxesURL is the route the readiness poll asks.
func SandboxesURL(port int) string { return ConformanceURL(port) + "/v2/sandboxes" }

// CreateTempDir makes the run's private directory: <TempBase>/aiboxd-conf.XXXXXX.
// An empty TempBase falls back to /tmp, which is what `$${TMPDIR:-/tmp}` does.
func CreateTempDir(tempBase string) (string, error) {
	base := tempBase
	if base == "" {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "aiboxd-conf.")
	if err != nil {
		return "", fmt.Errorf("create the run's temp directory under %s: %w", base, err)
	}
	return dir, nil
}

// nodeMeetsFloor reports whether the reported Node version is at least NodeMin.
// A version string that cannot be parsed is NOT good enough: the floor exists
// because @vercel/sandbox needs it, and guessing would defer the failure to a
// confusing ESM error inside the driver.
func nodeMeetsFloor(version, min string) bool {
	got, ok1 := parseVersion(version)
	want, ok2 := parseVersion(min)
	if !ok1 || !ok2 {
		return false
	}
	for i := 0; i < 3; i++ {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}

// parseVersion splits the MAJOR.MINOR.PATCH prefix of a version string. A `v`
// prefix and anything after the patch number (a prerelease tag) are ignored:
// `node --version` prints `v22.19.0` and the floor is written `22.19.0`.
func parseVersion(s string) ([3]int, bool) {
	var out [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	parts := strings.Split(s, ".")
	if len(parts) < 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		digits := parts[i]
		if i == 2 {
			if cut := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); cut >= 0 {
				digits = digits[:cut]
			}
		}
		n, ok := atoi(digits)
		if !ok {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// atoi is strconv.Atoi without the error value, kept local so the parser above
// reads as one decision.
func atoi(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}

// liveDriverPath is <conformance>/live.mjs, the driver whose exit code IS the
// command's.
func liveDriverPath(dirConformance string) string { return filepath.Join(dirConformance, "live.mjs") }
