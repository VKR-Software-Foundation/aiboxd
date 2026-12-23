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

// configEdit describes one key rewrite in an existing config.toml.
type configEdit struct {
	// key is the top-level TOML key to rewrite.
	key string
	// value is the replacement value, unquoted.
	value string
	// match decides whether an existing value should be rewritten; nil rewrites
	// every occurrence of key.
	match func(existing string) bool
	// insert adds key = "value" at the top when the key is absent.
	insert bool
}

// rewriteExistingConfig applies the in-place edits an install makes to an
// existing config.toml: the assets-dir fallback and, when the operator named
// -backend explicitly, the backend value. Every other line, comment and key is
// preserved byte for byte, including the trailing newline state.
func rewriteExistingConfig(body, oldAssetsDir, assetsDir, backend string, rewriteBackend bool) (string, bool) {
	edits := []configEdit{{
		key:   "assets-dir",
		value: assetsDir,
		match: func(existing string) bool { return existing == oldAssetsDir },
	}}
	if rewriteBackend {
		edits = append(edits, configEdit{key: "backend", value: backend, insert: true})
	}
	return rewriteConfigKeys(body, edits...)
}

// rewriteConfigKeys rewrites the named top-level keys in one pass over the
// config body. Lines outside those keys are untouched.
func rewriteConfigKeys(body string, edits ...configEdit) (string, bool) {
	lines := strings.Split(body, "\n")
	changed := false
	for _, edit := range edits {
		found := false
		topLevel := true
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "[") {
				topLevel = false
			}
			if !topLevel {
				continue
			}
			start, end, ok := configValueSpan(line, edit.key)
			if !ok {
				continue
			}
			found = true
			if edit.match != nil && !edit.match(line[start:end]) {
				continue
			}
			rewritten := line[:start] + edit.value + line[end:]
			if rewritten == line {
				continue
			}
			lines[i] = rewritten
			changed = true
		}
		if !found && edit.insert {
			added := edit.key + ` = "` + edit.value + `"`
			if len(lines) == 1 && lines[0] == "" {
				lines = []string{added}
			} else {
				lines = append([]string{added}, lines...)
			}
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	return strings.Join(lines, "\n"), true
}

// configValueSpan locates the value of a top-level `key = value` line. The
// returned range excludes any surrounding quotes so the quote style is
// preserved when only the value is replaced.
func configValueSpan(line, key string) (start, end int, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return 0, 0, false
	}
	eq := strings.Index(trimmed, "=")
	if eq < 0 || strings.TrimSpace(trimmed[:eq]) != key {
		return 0, 0, false
	}
	trimStart := strings.Index(line, trimmed)
	i := trimStart + eq + 1
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= len(line) {
		return i, i, true
	}
	if line[i] == '"' || line[i] == '\'' {
		q := line[i]
		if close := strings.IndexByte(line[i+1:], q); close >= 0 {
			return i + 1, i + 1 + close, true
		}
		return i + 1, len(line), true
	}
	end = i
	for end < len(line) && line[end] != ' ' && line[end] != '\t' && line[end] != '#' {
		end++
	}
	return i, end, true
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
