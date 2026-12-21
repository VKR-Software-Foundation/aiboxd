package config

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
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
//	key = true                      (boolean; parsed so an unknown key is blamed by name)
//	key = ["a", "b"]                (array of strings, one line)
//	[table]                         (one level: [log], and no nesting)
//
// Not supported, and therefore an error rather than a silent skip: multi-line
// arrays, inline tables, dotted keys, datetimes, literal strings.

// Error is a config file's failure, with the position that makes it fixable. It
// NEVER carries the file's content: the file holds the token, and an error is
// printed, logged and pasted into bug reports.
type Error struct {
	Path string
	Line int
	Msg  string
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", e.Path, e.Line, e.Msg)
	}
	return fmt.Sprintf("%s: %s", e.Path, e.Msg)
}

// Kind is a value's parsed shape.
type Kind int

const (
	KindString Kind = iota
	KindInt
	KindArray
	KindBool
)

// Value is one parsed right-hand side.
type Value struct {
	// Int is set for an integer (KindInt); Array for [..] (KindArray); Bool for
	// true/false; Str otherwise.
	Int   int64
	Str   string
	Array []string
	Bool  bool
	Kind  Kind
}

// Text is a value as the string a flag would have been given.
func (v Value) Text() string {
	switch v.Kind {
	case KindInt:
		return strconv.FormatInt(v.Int, 10)
	case KindArray:
		return strings.Join(v.Array, ",")
	case KindBool:
		return strconv.FormatBool(v.Bool)
	}
	return v.Str
}

// Doc is a parsed file: top-level keys and the one-level tables, each remembering
// the line it was declared on so an error can point at it.
//
// path is carried so an error raised by the APPLIER (an unknown key, a wrong type)
// names the file as well as the line: the applier is where a typo is usually found,
// and "line 4" with no filename is not actionable in a tree of config files.
type Doc struct {
	Path   string
	Top    map[string]Value
	Tables map[string]map[string]Value
	Lines  map[string]int
}

// Parse reads the subset described above.
//
// An EMPTY file is an error. A file that mounted but came up empty is a
// deployment fault, and running on defaults is the silent fallback this whole
// file exists to prevent — the same rule as an explicitly empty -auth-token.
func Parse(path string, r io.Reader) (*Doc, error) {
	doc := &Doc{
		Path:   path,
		Top:    map[string]Value{},
		Tables: map[string]map[string]Value{},
		Lines:  map[string]int{},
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
		line := strings.TrimSpace(StripComment(scr.Text()))
		if line == "" {
			continue
		}
		significant++

		if strings.HasPrefix(line, "[") {
			name, ok := TableHeader(line)
			if !ok {
				return nil, &Error{path, lineNo, fmt.Sprintf("malformed table header %q", line)}
			}
			if name == "" {
				return nil, &Error{path, lineNo, "the root table [] cannot be reopened"}
			}
			if strings.Contains(name, ".") {
				return nil, &Error{path, lineNo,
					fmt.Sprintf("nested table [%s] is not supported; this file has one level", name)}
			}
			if _, dup := doc.Tables[name]; dup {
				return nil, &Error{path, lineNo, fmt.Sprintf("duplicate table [%s]", name)}
			}
			doc.Tables[name] = map[string]Value{}
			doc.Lines[TableKeyPrefix(name)] = lineNo
			table = name
			continue
		}

		key, raw, ok := strings.Cut(line, "=")
		if !ok {
			return nil, &Error{path, lineNo,
				fmt.Sprintf("%q is not a `key = value` line (TOML comments start with #)", line)}
		}
		key = strings.TrimSpace(key)
		if !ValidKey(key) {
			return nil, &Error{path, lineNo, fmt.Sprintf("%q is not a bare key (letters, digits, - and _)", key)}
		}
		value, err := ParseValue(strings.TrimSpace(raw))
		if err != nil {
			return nil, &Error{path, lineNo, err.Error()}
		}

		lineKey := RootKey(key)
		where := "root"
		if table != "" {
			lineKey = TableKey(table, key)
			where = "[" + table + "]"
		}
		if prev, dup := doc.Lines[lineKey]; dup {
			return nil, &Error{path, lineNo,
				fmt.Sprintf("duplicate key %q in %s (first at line %d)", key, where, prev)}
		}
		doc.Lines[lineKey] = lineNo
		if table == "" {
			doc.Top[key] = value
		} else {
			doc.Tables[table][key] = value
		}
	}
	if err := scr.Err(); err != nil {
		return nil, &Error{path, lineNo, fmt.Sprintf("read: %v", err)}
	}
	if significant == 0 {
		return nil, &Error{path, 0, "the file holds no settings; an empty config file is an " +
			"error rather than a request for defaults, because a file that failed to mount must " +
			"not start a daemon on values nobody chose"}
	}
	return doc, nil
}

// StripComment removes a trailing # comment, ignoring # inside a double-quoted
// string.
func StripComment(line string) string {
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

// TableHeader parses "[name]".
func TableHeader(line string) (string, bool) {
	if !strings.HasSuffix(line, "]") {
		return "", false
	}
	return strings.TrimSpace(line[1 : len(line)-1]), true
}

// ValidKey accepts the bare keys TOML allows, which are also the flag names.
func ValidKey(k string) bool {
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
