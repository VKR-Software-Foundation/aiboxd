package install

import (
	"fmt"
	"path/filepath"
	"strings"
)

// BackendFake and BackendReal are the two daemon backends the installer may
// write into config.toml.
const (
	BackendFake = "fake"
	BackendReal = "real"
)

// resolvedBackend is Backend when set, otherwise the fake backend. A literal
// Opts with an empty field still resolves a valid default.
func resolvedBackend(opts *Opts) string {
	if opts.Backend != "" {
		return opts.Backend
	}
	return BackendFake
}

// validateBackend refuses a backend other than fake or real before any write.
func validateBackend(opts *Opts) error {
	switch b := resolvedBackend(opts); b {
	case BackendFake, BackendReal:
		return nil
	default:
		return fmt.Errorf("backend %q is not a backend (want %q or %q)", b, BackendFake, BackendReal)
	}
}

// ConfigExample is the generated /etc/aiboxd/config.toml.example.
func ConfigExample(assetsPrefix string) string {
	return configExampleWithPaths(assetsPrefix, defaultStateDir, defaultLogFile, BackendFake)
}

// rewriteAssetsDir replaces the assets-dir value in an existing config when it
// still names oldDir and the install fell back to newDir. Every other line,
// comment and key is preserved.
func rewriteAssetsDir(body, oldDir, newDir string) (string, bool) {
	lines := strings.Split(body, "\n")
	changed := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		eq := strings.Index(trimmed, "=")
		if eq < 0 || strings.TrimSpace(trimmed[:eq]) != "assets-dir" {
			continue
		}
		for _, q := range []string{`"`, `'`} {
			old := q + oldDir + q
			if idx := strings.Index(line, old); idx >= 0 {
				lines[i] = line[:idx] + q + newDir + q + line[idx+len(old):]
				changed = true
				break
			}
		}
	}
	if !changed {
		return body, false
	}
	return strings.Join(lines, "\n"), true
}

// configExampleWithPaths generates the example naming the given state, log and
// backend settings. The state paths, asset root, backend and log file are
// always ACTIVE: install created the runtime directories, so the daemon should
// run from exactly what install wrote.
func configExampleWithPaths(assetsPrefix, stateDir, logFile, backend string) string {
	stateDir = filepath.Clean(stateDir)
	logFile = filepath.Clean(logFile)
	stateKeys := `# State paths and the asset root are active: install created the state, jail
# and cache directories (mode 0755) and the daemon uses them as written.
token-file = "` + stateDir + `/token"
chroot-base = "` + stateDir + `/jail"
cache-dir = "` + stateDir + `/cache"
assets-dir = "` + assetsPrefix + `"`
	return `# aiboxd configuration. Installed by ` + "`aiboxd install`" + `; see ` + "`aiboxd help`" + ` and
# ` + "`aiboxd run -h`" + ` for every key. Precedence: flag > environment > this file >
# default.
#
# "fake" runs with no Firecracker, no root and no network — the way to prove
# this unit and this file before switching to "real".
backend = "` + backend + `"

# The Vercel-compatible API. Empty runs the built-in demo instead of serving.
http = "127.0.0.1:8081"

# How many sandboxes this daemon will hold at once. 0 (the default) is uncapped.
# At the limit a create is refused with HTTP 503 sandbox_capacity_exhausted BEFORE
# anything is provisioned. Note the client retries 5xx, so a refused create is
# seen as up to three POSTs.
# max-sandboxes = 8

# The jailer's no-file limit. 0 derives min(the daemon's hard RLIMIT_NOFILE, the
# ceiling below); raise the ceiling only if the VMM needs more descriptors than
# that, and prefer raising the daemon's hard limit (LimitNOFILE= in the unit).
# vmm-no-file = 0
# vmm-no-file-ceiling = 1048576

# The guest's resolver list. Left unset, it is derived from /etc/resolv.conf
# with every 127.0.0.0/8 entry skipped.
# dns = ["192.0.2.53"]

# auth-token is NOT set here on purpose: run generates 32 random bytes on first
# start and persists them 0600 at the token file, printing only the path.
# ` + "`aiboxd install`" + ` widens an existing token to 0640 root:aiboxd when the
# aiboxd group exists; setting it in this file puts the secret in /etc, so
# prefer the generated file at ` + stateDir + `/token (moved with token-file).

` + stateKeys + `

[log]
file = "` + logFile + `"
`
}
