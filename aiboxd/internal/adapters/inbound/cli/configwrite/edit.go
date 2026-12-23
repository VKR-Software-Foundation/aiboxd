package configwrite

import (
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
	installconfig "aiboxd/internal/adapters/outbound/host/install/config"
)

// This file is the read side and the edit primitives: what the file holds, how
// one line is removed, how a candidate body is validated, and how a new body
// reaches the disk. The verbs themselves live in verbs.go.

// readExisting reads the file, refusing a missing one. Nothing here creates it.
func readExisting(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", errNotExist(path)
		}
		return "", err
	}
	return string(b), nil
}

// topKeys is every top-level key the file carries, in file order.
func topKeys(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") {
			break
		}
		eq := strings.Index(trimmed, "=")
		if eq < 0 {
			continue
		}
		k := strings.Trim(strings.TrimSpace(trimmed[:eq]), `"'`)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// removeKey drops every top-level KEY line, preserving CRLF and the rest of the
// file byte for byte.
func removeKey(body, key string) (string, bool) {
	lines := strings.Split(body, "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	inRoot := true
	for _, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		trimmed := strings.TrimSpace(line)
		if inRoot && strings.HasPrefix(trimmed, "[") {
			inRoot = false
		}
		if inRoot && !strings.HasPrefix(trimmed, "#") {
			if eq := strings.Index(trimmed, "="); eq >= 0 {
				candidate := strings.Trim(strings.TrimSpace(trimmed[:eq]), `"'`)
				if candidate == key {
					changed = true
					continue
				}
			}
		}
		kept = append(kept, raw)
	}
	if !changed {
		return body, false
	}
	return strings.Join(kept, "\n"), true
}

// validateBody applies the SAME validator configcmd uses to a candidate body,
// from memory, so a refused candidate never reaches the disk. The text goes
// through a temp file only because the validator opens a path; the file is
// removed before this returns and is never the config file.
func validateBody(path, body string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-validate-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := io.WriteString(tmp, body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_, _, _, err = options.ResolveConfigFile(name)
	return err
}

// writeAtomic replaces path with body through a temp file in the same directory:
// write, fsync, chmod to the original mode, rename.
func writeAtomic(path, body string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := io.WriteString(tmp, body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// setKey rewrites one key's line in body, reporting the previous value whether
// it was present, and whether the body actually changed. The rewrite itself is
// install/config's, so quote style and CRLF are its business, not ours.
func setKey(body, key, value string) (next, previous string, had, changed bool) {
	previous, had = installconfig.TopLevelValue(body, key)
	next, changed = installconfig.RewriteKey(body, key, value)
	if had && previous == value {
		changed = false
		next = body
	}
	return next, previous, had, changed
}

// sortedKeys returns the reloadable key set, comma-separated and sorted.
func sortedKeys(set map[string]bool) string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}
