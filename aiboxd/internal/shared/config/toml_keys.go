package config

import (
	"fmt"
	"path/filepath"
	"sort"
)

// This file is the parsed file's ACCESSORS and the [log] table's validation: the
// sorted key lists a report walks, the line-number keys an error points at, and
// the one table the daemon acts on.
//
// It is separate from toml.go (the parse) because these are asked AFTER the parse
// has succeeded, by the applier and the report.

// "root.<key>"; TopKeys and the lookups must agree with it.
func RootKey(key string) string { return "root." + key }

// TableKey is the line-number key for a key inside a table.
func TableKey(table, key string) string { return TableKeyPrefix(table) + key }

// TableKeyPrefix is the line-number key for the table DECLARATION itself.
func TableKeyPrefix(table string) string { return "[" + table + "]." }

// TopKeys returns the top-level keys in sorted order, so an error and a report
// walk them the same way.
func (d *Doc) TopKeys() []string {
	keys := make([]string, 0, len(d.Top))
	for k := range d.Top {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ValidateLogFile is the [log] file's one rule: an empty path is fine (stderr), and
// any other must be absolute. A relative one depends on the daemon's working
// directory, which under a service manager is /. It is separate from OpenLog so
// `aiboxd config` can apply the same rule without opening the file.
func ValidateLogFile(path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("[log] file = %q: it must be an absolute path; a relative "+
			"one depends on the daemon's working directory, which under a service manager is /",
			path)
	}
	return nil
}
