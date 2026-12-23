package configwrite

import (
	"io"
	"os"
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
// from memory, so a refused candidate never reaches the disk.
//
// Nothing here touches the filesystem and path is used only to label errors. The
// body is parsed with the existing TOML parser (sharedconfig.Parse, reached
// through options.ResolveConfigBody) rather than written to a temp file first:
// creating a temp file in the config's directory needs WRITE permission on that
// directory, which is a different and stronger privilege than the write
// permission on the config file itself, and a group member who may edit the file
// in a root-owned /etc/aiboxd must not be refused before their value is even
// looked at.
func validateBody(path, body string) error {
	_, _, _, err := options.ResolveConfigBody(path, []byte(body))
	return err
}

// writeAtomic replaces path's contents with body by writing the EXISTING file in
// place: open it O_WRONLY|O_TRUNC, write, fsync, close.
//
// It does not write a temp file and rename: rename(2) into a directory requires
// write permission on that directory, so the rename form demanded a privilege
// the caller does not need and may not have. Opening path for writing needs only
// the permission the caller already has on the file.
//
// Because the write goes to the file's own inode, the mode and the owner are
// left exactly as they were; there is no chmod and no new inode to get them
// wrong.
//
// TRADE-OFF, accepted deliberately: a write interrupted mid-way (power loss,
// SIGKILL) can leave a truncated file, which the rename form could not. The
// mitigation is the caller's ordering - the candidate has already been validated
// from memory, so the file was known-good before the call and the body being
// written is known-good, and every refusal happens before this point.
func writeAtomic(path, body string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(f, body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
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
