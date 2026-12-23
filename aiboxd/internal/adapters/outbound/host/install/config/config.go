package config

import (
	"path/filepath"
	"strings"
)

// RewriteKey replaces the value of the top-level key in body in place,
// preserving every other line, the quote style and the file's line endings. It
// reports whether the body changed; an absent key is left alone.
func RewriteKey(body, key, value string) (string, bool) {
	return rewriteConfigKeys(body, configEdit{key: key, value: value})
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

// RewriteExistingConfig applies the in-place edits an install makes to an
// existing config.toml: the assets-dir fallback and, when the operator named
// -backend explicitly, the backend value. Every other line, comment and key is
// preserved byte for byte, including the trailing newline state and CRLF
// endings. extraOldAssetsDirs name prefixes an earlier install recorded, so a
// relocated value is updated rather than left stale.
func RewriteExistingConfig(body, oldAssetsDir, assetsDir, backend string, rewriteBackend bool, extraOldAssetsDirs ...string) (string, bool) {
	olds := append([]string{oldAssetsDir}, extraOldAssetsDirs...)
	edits := []configEdit{{
		key:   "assets-dir",
		value: assetsDir,
		match: func(existing string) bool {
			for _, old := range olds {
				if old != "" && existing == old {
					return true
				}
			}
			return false
		},
	}}
	if rewriteBackend {
		edits = append(edits, configEdit{key: "backend", value: backend, insert: true})
	}
	return rewriteConfigKeys(body, edits...)
}

// TopLevelValue returns the value of a bare top-level key in body, unquoted,
// using the same section-, array- and quote-aware scanner as the rewriter. A
// quoted key or a key inside a table is not returned.
func TopLevelValue(body, key string) (string, bool) {
	for _, m := range findTopLevel(body, key) {
		if m.quotedKey {
			continue
		}
		return m.value, true
	}
	return "", false
}

// topLevelMatch is one top-level occurrence of a key in a config body.
type topLevelMatch struct {
	line      int
	lineText  string
	start     int
	end       int
	value     string
	quote     byte
	quotedKey bool
}

// findTopLevel scans body for top-level occurrences of key. Table headers end
// the root table, multi-line array continuations are not headers, quoted keys
// are unquoted for comparison, and escaped quotes in values are skipped.
func findTopLevel(body, key string) []topLevelMatch {
	lines := strings.Split(body, "\n")
	var out []topLevelMatch
	arrayDepth := 0
	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if arrayDepth == 0 && isTableHeader(trimmed) {
			break
		}
		if arrayDepth == 0 && !strings.HasPrefix(trimmed, "#") {
			if m, ok := matchTopLevelKey(i, line, key); ok {
				out = append(out, m)
			}
		}
		arrayDepth = updateBracketDepth(arrayDepth, line)
	}
	return out
}

func matchTopLevelKey(lineNo int, line, key string) (topLevelMatch, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return topLevelMatch{}, false
	}
	eq := strings.Index(trimmed, "=")
	if eq < 0 {
		return topLevelMatch{}, false
	}
	rawKey := strings.TrimSpace(trimmed[:eq])
	quotedKey := false
	if len(rawKey) >= 2 && (rawKey[0] == '"' || rawKey[0] == '\'') && rawKey[len(rawKey)-1] == rawKey[0] {
		rawKey = rawKey[1 : len(rawKey)-1]
		quotedKey = true
	}
	if rawKey != key {
		return topLevelMatch{}, false
	}
	trimStart := strings.Index(line, trimmed)
	i := trimStart + eq + 1
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	m := topLevelMatch{line: lineNo, lineText: line, quotedKey: quotedKey}
	if i >= len(line) || line[i] == '#' {
		m.start, m.end = i, i
		return m, true
	}
	if line[i] == '"' || line[i] == '\'' {
		m.quote = line[i]
		if close := findClosingQuote(line[i+1:], line[i]); close >= 0 {
			m.start, m.end = i+1, i+1+close
		} else {
			m.start, m.end = i+1, len(line)
		}
	} else {
		m.start = i
		end := i
		for end < len(line) && line[end] != ' ' && line[end] != '\t' && line[end] != '#' && line[end] != '\r' {
			end++
		}
		m.end = end
	}
	m.value = line[m.start:m.end]
	return m, true
}

// findClosingQuote returns the index of the closing q in s, skipping
// backslash-escaped quotes inside a double-quoted string.
func findClosingQuote(s string, q byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && q == '"' {
			i++
			continue
		}
		if s[i] == q {
			return i
		}
	}
	return -1
}

// isTableHeader reports whether trimmed is a `[table]` header (optionally
// followed by a comment), not an array continuation line.
func isTableHeader(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "[") {
		return false
	}
	inString := false
	for i := 0; i < len(trimmed); i++ {
		switch trimmed[i] {
		case '"':
			inString = !inString
		case '#':
			if !inString {
				trimmed = strings.TrimSpace(trimmed[:i])
				i = len(trimmed)
			}
		}
	}
	return strings.HasSuffix(trimmed, "]")
}

// updateBracketDepth tracks open '[' brackets of a multi-line array, ignoring
// quoted strings and comments.
func updateBracketDepth(depth int, line string) int {
	var quote byte
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '#':
			return depth
		case '"', '\'':
			quote = c
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		}
	}
	return depth
}

// keyNeedsQuotes reports whether the config key's schema kind is a string, so
// an unquoted replacement must be quoted. The integer and array keys mirror the
// daemon's flags (inbound/cli/options/flags/registration.go); that schema lives
// in the inbound CLI and cannot be imported from this outbound slice.
func keyNeedsQuotes(key string) bool {
	switch key {
	case "max-sandboxes", "mem", "vcpus", "vmm-no-file", "vmm-no-file-ceiling",
		"vmm-uid", "vmm-gid", "dns":
		return false
	default:
		return true
	}
}

// rewriteConfigKeys rewrites the named top-level keys in one pass over the
// config body. Lines outside those keys are untouched.
func rewriteConfigKeys(body string, edits ...configEdit) (string, bool) {
	lines := strings.Split(body, "\n")
	crlf := strings.Contains(body, "\r\n")
	changed := false
	for _, edit := range edits {
		matches := findTopLevel(strings.Join(lines, "\n"), edit.key)
		if len(matches) == 0 {
			if !edit.insert {
				continue
			}
			added := edit.key + ` = "` + edit.value + `"`
			if crlf {
				added += "\r"
			}
			if len(lines) == 1 && lines[0] == "" {
				lines = []string{added}
			} else {
				lines = append([]string{added}, lines...)
			}
			changed = true
			continue
		}
		for _, m := range matches {
			if edit.match != nil && !edit.match(m.value) {
				continue
			}
			replacement := edit.value
			if m.quote == 0 {
				if keyNeedsQuotes(edit.key) {
					replacement = `"` + edit.value + `"`
				}
				if m.start == m.end && replacement != "" && m.start > 0 {
					prev := m.lineText[m.start-1]
					if prev != ' ' && prev != '\t' {
						replacement = " " + replacement
					}
				}
			}
			raw := lines[m.line]
			cr := ""
			if strings.HasSuffix(raw, "\r") {
				cr = "\r"
			}
			rewritten := m.lineText[:m.start] + replacement + m.lineText[m.end:] + cr
			if rewritten == raw {
				continue
			}
			lines[m.line] = rewritten
			changed = true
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
func ExampleWithPaths(assetsPrefix, stateDir, logFile, backend string) string {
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
