package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// This file is the -config file: a deliberately small subset of TOML, plus the
// [log] table that says where a `run` daemon writes.
//
// WHY TOML AND NOT JSON. The file is written by hand, in a unit file's comment or
// an /etc tree, and half of what it holds is PATHS. JSON would escape every
// backslash and, more to the point, would have no comment: the one thing an
// operator needs next to `jailer = "/opt/..."` is one line saying where that path
// comes from. TOML gives comments, bare keys that are exactly the flag names
// (`chroot-base = "..."` is `-chroot-base`), and no dependency — the parser below
// is 200 lines and the stdlib has none.
//
// The format is a SUBSET on purpose and it is STRICT: an unknown key, an unknown
// table, a duplicate, a wrong type or a line this parser does not understand is
// an error naming the file and the line. A config file whose typo falls back to a
// default is worse than no config file, and for -auth-token and -chroot-base it
// is the difference between "refuses to start" and "started against the wrong
// directory".
//
// Supported:
//
//	# a comment to end of line
//	key = "string"                  (basic string, \" \\ \n \t escapes)
//	key = 256                       (decimal integer, optional sign)
//	key = ["a", "b"]                (array of strings, one line)
//	[table]                         (one level: [log], and no nesting)
//
// Not supported, and therefore an error rather than a silent skip: multi-line
// arrays, inline tables, dotted keys, datetimes, booleans, literal strings.

// configError is a config file's failure, with the position that makes it
// fixable. It NEVER carries the file's content: the file holds the token, and an
// error is printed, logged and pasted into bug reports.
type configError struct {
	Path string
	Line int
	Msg  string
}

func (e *configError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Msg)
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Msg)
}

// configValue is one parsed right-hand side.
type configValue struct {
	// Int is set for an integer (KindInt); Array for [..] (KindArray); Bool for
	// true/false; Str otherwise.
	Int   int64
	Str   string
	Array []string
	Bool  bool
	Kind  configKind
}

type configKind int

const (
	kindString configKind = iota
	kindInt
	kindArray
	kindBool
)

// configDoc is a parsed file: top-level keys and the one-level tables, each
// remembering the line it was declared on so an error can point at it.
//
// path is carried so an error raised by the APPLIER (an unknown key, a wrong type)
// names the file as well as the line: the applier is where a typo is usually found,
// and "line 4" with no filename is not actionable in a tree of config files.
type configDoc struct {
	path   string
	top    map[string]configValue
	tables map[string]map[string]configValue
	lines  map[string]int
}

// parseConfig reads the subset described above.
//
// An EMPTY file is an error. A file that mounted but came up empty is a
// deployment fault, and running on defaults is the silent fallback this whole
// file exists to prevent — the same rule as an explicitly empty -auth-token.
func parseConfig(path string, r io.Reader) (*configDoc, error) {
	doc := &configDoc{
		path:   path,
		top:    map[string]configValue{},
		tables: map[string]map[string]configValue{},
		lines:  map[string]int{},
	}
	scr := bufio.NewScanner(r)
	// 64 KiB per line: an array of resolvers is short, but a fat finger pasting a
	// PEM into a value must be a line error rather than "token too long".
	scr.Buffer(make([]byte, 0, 4096), 64*1024)

	table := ""
	lineNo := 0
	significant := 0
	for scr.Scan() {
		lineNo++
		line := strings.TrimSpace(stripComment(scr.Text()))
		if line == "" {
			continue
		}
		significant++

		if strings.HasPrefix(line, "[") {
			name, ok := tableHeader(line)
			if !ok {
				return nil, &configError{path, lineNo, fmt.Sprintf("malformed table header %q", line)}
			}
			if name == "" {
				return nil, &configError{path, lineNo, "the root table [] cannot be reopened"}
			}
			if strings.Contains(name, ".") {
				return nil, &configError{path, lineNo,
					fmt.Sprintf("nested table [%s] is not supported; this file has one level", name)}
			}
			if _, dup := doc.tables[name]; dup {
				return nil, &configError{path, lineNo, fmt.Sprintf("duplicate table [%s]", name)}
			}
			doc.tables[name] = map[string]configValue{}
			doc.lines["[table]."+name] = lineNo
			table = name
			continue
		}

		key, raw, ok := strings.Cut(line, "=")
		if !ok {
			return nil, &configError{path, lineNo,
				fmt.Sprintf("%q is not a `key = value` line (TOML comments start with #)", line)}
		}
		key = strings.TrimSpace(key)
		if !validKey(key) {
			return nil, &configError{path, lineNo, fmt.Sprintf("%q is not a bare key (letters, digits, - and _)", key)}
		}
		value, err := parseValue(strings.TrimSpace(raw))
		if err != nil {
			return nil, &configError{path, lineNo, err.Error()}
		}

		lineKey := rootKey(key)
		where := "root"
		if table != "" {
			lineKey = tableKey(table, key)
			where = "[" + table + "]"
		}
		if prev, dup := doc.lines[lineKey]; dup {
			return nil, &configError{path, lineNo,
				fmt.Sprintf("duplicate key %q in %s (first at line %d)", key, where, prev)}
		}
		doc.lines[lineKey] = lineNo
		if table == "" {
			doc.top[key] = value
		} else {
			doc.tables[table][key] = value
		}
	}
	if err := scr.Err(); err != nil {
		return nil, &configError{path, lineNo, fmt.Sprintf("read: %v", err)}
	}
	if significant == 0 {
		return nil, &configError{path, 0, "the file holds no settings; an empty config file is an " +
			"error rather than a request for defaults, because a file that failed to mount must " +
			"not start a daemon on values nobody chose"}
	}
	return doc, nil
}

// stripComment removes a trailing # comment, ignoring # inside a double-quoted
// string.
func stripComment(line string) string {
	inString, escaped := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case escaped:
			escaped = false
		case c == '\\' && inString:
			escaped = true
		case c == '"':
			inString = !inString
		case c == '#' && !inString:
			return line[:i]
		}
	}
	return line
}

// tableHeader parses "[name]".
func tableHeader(line string) (string, bool) {
	if !strings.HasSuffix(line, "]") {
		return "", false
	}
	return strings.TrimSpace(line[1 : len(line)-1]), true
}

// validKey accepts the bare keys TOML allows, which are also the flag names.
func validKey(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

// parseValue reads one right-hand side.
func parseValue(raw string) (configValue, error) {
	if raw == "" {
		return configValue{}, errors.New("empty value; write \"\" for an empty string")
	}
	switch {
	case strings.HasPrefix(raw, `"`):
		s, rest, err := parseBasicString(raw)
		if err != nil {
			return configValue{}, err
		}
		if strings.TrimSpace(rest) != "" {
			return configValue{}, fmt.Errorf("trailing %q after a string value", strings.TrimSpace(rest))
		}
		return configValue{Kind: kindString, Str: s}, nil
	case raw == "true" || raw == "false":
		// A boolean is PARSED rather than refused, so an unknown key holding one
		// is reported as "unknown key" and not as "unsupported value". The
		// difference is the operator's whole diagnosis: `watch = true` is a key
		// this daemon does not have, and the old error accused the value.
		return configValue{Kind: kindBool, Bool: raw == "true"}, nil
	case strings.HasPrefix(raw, "["):
		if !strings.HasSuffix(raw, "]") {
			return configValue{}, errors.New("array must be closed with ] on the same line")
		}
		inner := strings.TrimSpace(raw[1 : len(raw)-1])
		out := configValue{Kind: kindArray}
		if inner == "" {
			return out, nil
		}
		rest := inner
		for {
			rest = strings.TrimSpace(rest)
			if !strings.HasPrefix(rest, `"`) {
				return configValue{}, fmt.Errorf("array element %q is not a string; only strings are "+
					"supported in an array", rest)
			}
			s, after, err := parseBasicString(rest)
			if err != nil {
				return configValue{}, err
			}
			out.Array = append(out.Array, s)
			rest = strings.TrimSpace(after)
			if rest == "" {
				return out, nil
			}
			if rest[0] != ',' {
				return configValue{}, fmt.Errorf("array elements must be separated by commas; found %q", rest)
			}
			rest = rest[1:]
		}
	case strings.HasPrefix(raw, "'"):
		return configValue{}, errors.New("literal strings (') are not supported; use \"...\"")
	case strings.HasPrefix(raw, "{"):
		return configValue{}, errors.New("inline tables are not supported")
	default:
		if n, err := parseDecimal(raw); err == nil {
			return configValue{Kind: kindInt, Int: n}, nil
		}
		return configValue{}, fmt.Errorf("%q is not a value this file supports: quote it as a "+
			"string, or write a decimal integer", raw)
	}
}

// parseBasicString reads a "..." string and returns it with the text after it.
func parseBasicString(raw string) (string, string, error) {
	var b strings.Builder
	for i := 1; i < len(raw); i++ {
		switch c := raw[i]; c {
		case '\\':
			if i+1 >= len(raw) {
				return "", "", errors.New("a string ends in a lone backslash")
			}
			i++
			switch raw[i] {
			case '"':
				b.WriteByte('"')
			case '\\':
				b.WriteByte('\\')
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			default:
				return "", "", fmt.Errorf("unsupported escape \\%c", raw[i])
			}
		case '"':
			return b.String(), raw[i+1:], nil
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.New("unterminated string")
}

// parseDecimal reads a base-10 integer with an optional sign.
func parseDecimal(raw string) (int64, error) {
	var n int64
	var sign int64 = 1
	i := 0
	if raw[0] == '-' || raw[0] == '+' {
		if raw[0] == '-' {
			sign = -1
		}
		i++
	}
	if i == len(raw) {
		return 0, errors.New("sign with no digits")
	}
	for ; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, errors.New("not a decimal integer")
		}
		n = n*10 + int64(raw[i]-'0')
		if n > 1<<31 {
			return 0, errors.New("integer out of range")
		}
	}
	return sign * n, nil
}

// readConfig opens and parses path. A MISSING file is an error: -config is a
// promise about where the configuration lives.
func readConfig(path string) (*configDoc, error) {
	f, err := os.Open(path)
	if err != nil {
		// os.Open's *PathError already renders `open <path>: <reason>`, so the
		// wrapped error IS the message: no path, and no flag name, in front of it.
		return nil, err
	}
	defer f.Close()
	return parseConfig(path, f)
}

// logFileName is the [log] table's only key: where a `run` daemon writes. Empty
// means stderr, which is what a service manager collects and what a foreground
// run shows.
const logFileName = "file"

// openLog opens the daemon's log. It is where a `run` daemon writes its startup
// report and its sweep line, and it is the CLI's answer to `>log 2>&1`: the
// process opens its own append-only file, creating its parent directory, so a
// deployment needs no shell redirect to keep a log and an operator needs nobody
// else's tee to see it as it happens.
//
// An empty path returns fallback unchanged: with no configured file the daemon
// logs to its inherited stderr, which is what a terminal and a service manager
// each already collect.
func openLog(path string, fallback io.Writer) (io.Writer, func() error, error) {
	if path == "" {
		return fallback, func() error { return nil }, nil
	}
	if err := validateLogFile(path); err != nil {
		return nil, nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, fmt.Errorf("create the log directory for %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o640)
	if err != nil {
		return nil, nil, fmt.Errorf("open the log %s: %w", path, err)
	}
	return f, f.Close, nil
}

// validateLogFile is the [log] file's one rule: an empty path is fine (stderr), and
// any other must be absolute. A relative one depends on the daemon's working
// directory, which under a service manager is /. It is separate from openLog so
// `aiboxd config` can apply the same rule without opening the file.
func validateLogFile(path string) error {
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
