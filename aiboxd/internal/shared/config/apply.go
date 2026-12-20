package config

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// This file is where a config file becomes a CLOSED set of settings and where a
// setting's SOURCE is recorded rather than inferred.
//
// THE PRECEDENCE, and it is the whole point of the file:
//
//	flag  >  environment (AIBOXD_*)  >  -config file  >  the flag's default
//
// The resolver applies the sources in REVERSE — lowest first — and lets each
// higher source overwrite: the flag set is born with its defaults, the config file
// is written onto it, the environment over that, and the flags are parsed LAST, so
// a flag argument simply overwrites whatever is below it. Nothing asks "which
// source won?"; the order of application IS the answer, so there is no second
// precedence rule to drift.
//
// A package that applied values without recording that order would have one
// "was it set" per setting and a new one per source; Source and SourceValue make
// the tracking a property of the flag value rather than a convention at each call
// site.

// Source is where a resolved value came from. The ordering IS the precedence: a
// later, higher source overwrites a lower one, and a repeated write from the same
// source is idempotent.
type Source int

const (
	SourceDefault Source = iota
	SourceConfig
	SourceEnv
	SourceFlag
)

// Carried is implemented by every flag.Value whose source has to be remembered.
// A plain string flag does not need it: its source is only ever a flag argument or
// the config file, and the config is applied before the flags are parsed, so the
// flag overwrites blindly and whatever is left is the file's.
type Carried interface {
	Carried(Source)
}

// SourceValue is a string flag that remembers whether it was SET and by which
// source.
//
// flag.StringVar's own value cannot: once the config file has written a value, the
// set holds it indistinguishably from a default, so "was -auth-token passed?" is
// unanswerable and nothing can tell whether the environment may fill the gap.
// Every write goes through Set, whoever makes it, so the recording is a property
// of the flag rather than a convention at each call site.
type SourceValue struct {
	Value string
	From  Source
}

func (v *SourceValue) String() string { return v.Value }

// Set is the flag's parser AND the flag-source writer.
func (v *SourceValue) Set(s string) error {
	v.Value = s
	v.take(SourceFlag)
	return nil
}

// Get makes a declared-type query see a string.
func (v *SourceValue) Get() any { return v.Value }

// SetFrom is the write a NON-flag source makes, recording that source.
func (v *SourceValue) SetFrom(s string, from Source) {
	v.Value = s
	v.take(from)
}

// Carried records that a source supplied the value.
func (v *SourceValue) Carried(s Source) { v.From = s }

func (v *SourceValue) take(s Source) {
	if s >= v.From {
		v.From = s
	}
}

// Setting is one config file key, and how a flag's parsed type must match it.
type Setting int

const (
	// SettingString is a key whose value is a string.
	SettingString Setting = iota
	// SettingInt is a key whose value is a decimal integer.
	SettingInt
	// SettingArray is a key whose value is an array of strings.
	SettingArray
	// SettingFlag is a key handed to its flag's own Set, for a flag value with
	// bespoke precedence (a list that replaces rather than appends).
	SettingFlag
)

// Binding is one setting: the bare key, the flag of the same spelling, and either a
// declared file type or the setting's own delivery rule.
type Binding struct {
	Key  string
	Kind Setting
	// Rule, when set, delivers the file value and is the whole rule: it sees the
	// real *flag.Flag, so a value whose precedence is bespoke (a list that replaces
	// a lower rung) is handled by the setting that knows it. Kind is ignored.
	Rule func(f *flag.Flag, v Value) error
	// Assert, when set, refuses a value before it is delivered, with the line.
	Assert func(v Value) error
}

// Schema is every key and table a config file may carry. It is a CLOSED set: an
// unknown key or table is an error naming it, because a typo in `auth-token` falls
// back to "no token", which under a service manager is "fail to start" and under a
// shell is a daemon nobody authenticated.
type Schema struct {
	// Keys is every top-level key the file may carry, one per flag of the `run`
	// set, same name, same spelling, so `chroot-base = "..."` is
	// `-chroot-base`.
	Keys map[string]Binding
	// Tables is every table, and the keys each accepts.
	Tables map[string]map[string]bool
}

// Read opens and parses path. A MISSING file is an error: -config is a promise
// about where the configuration lives.
func Read(path string) (*Doc, error) {
	f, err := os.Open(path)
	if err != nil {
		// os.Open's *PathError already renders `open <path>: <reason>`, so the
		// wrapped error IS the message: no path, and no flag name, in front of it.
		return nil, err
	}
	defer f.Close()
	return Parse(path, f)
}

// Apply writes every key of doc onto fs and returns the [log] file.
//
// The ORDER is unknown things first, so a typo is all the operator sees, then the
// values.
func Apply(doc *Doc, schema Schema, fs *flag.FlagSet) (string, error) {
	for table, keys := range doc.Tables {
		allowed, ok := schema.Tables[table]
		if !ok {
			return "", &Error{doc.Path, doc.Lines[TableKeyPrefix(table)],
				fmt.Sprintf("unknown table [%s]", table)}
		}
		for key := range keys {
			if !allowed[key] {
				return "", &Error{doc.Path, doc.Lines[TableKey(table, key)],
					fmt.Sprintf("unknown key %q in table [%s]", key, table)}
			}
		}
	}
	for _, key := range doc.TopKeys() {
		if _, ok := schema.Keys[key]; !ok {
			return "", &Error{doc.Path, doc.Lines[RootKey(key)],
				fmt.Sprintf("unknown key %q; the accepted keys are the flags of `run` "+
					"(see `aiboxd run -h`)", key)}
		}
	}

	logFile := ""
	for key, value := range doc.Tables[LogTable] {
		if key == LogFileKey {
			logFile = value.Text()
		}
	}

	for _, key := range doc.TopKeys() {
		if err := ApplyKey(fs, schema, key, doc.Top[key]); err != nil {
			return "", &Error{doc.Path, doc.Lines[RootKey(key)], err.Error()}
		}
	}
	return logFile, nil
}

// LogTable and LogFileKey name the one table: where a `run` daemon writes.
const (
	LogTable   = "log"
	LogFileKey = "file"
)

// ApplyKey hands one value to its real flag, checking the kind against the
// setting's declared type first: `mem = "lots"` is an error WITH A LINE NUMBER
// here, not an integer parse failure three layers down with none.
func ApplyKey(fs *flag.FlagSet, schema Schema, name string, v Value) error {
	b, ok := schema.Keys[name]
	if !ok {
		// Unreachable via Apply (which checks the key set first), and still an
		// error rather than a silent skip.
		return fmt.Errorf("no flag -%s for this config key", name)
	}
	f := fs.Lookup(name)
	if f == nil {
		return fmt.Errorf("no flag -%s for this config key", name)
	}
	if b.Assert != nil {
		if err := b.Assert(v); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if b.Rule != nil {
		return b.Rule(f, v)
	}
	switch b.Kind {
	case SettingArray:
		if v.Kind != KindArray {
			return fmt.Errorf("%s must be an array of strings, e.g. [\"203.0.113.9\"]", name)
		}
		for _, s := range v.Array {
			if err := f.Value.Set(s); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	case SettingFlag:
		return f.Value.Set(v.Text())
	case SettingInt:
		if v.Kind != KindInt {
			return fmt.Errorf("%s must be an integer, got the string %q", name, v.Str)
		}
		if err := f.Value.Set(strconv.FormatInt(v.Int, 10)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	case SettingString:
		if v.Kind != KindString {
			switch v.Kind {
			case KindInt:
				return fmt.Errorf("%s must be a string, got the integer %d", name, v.Int)
			case KindArray:
				return fmt.Errorf("%s does not take an array", name)
			case KindBool:
				return fmt.Errorf("%s does not take true/false; the accepted keys are the flags of `run`", name)
			}
			return fmt.Errorf("%s must be a string", name)
		}
		if err := f.Value.Set(v.Str); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if c, ok := f.Value.(Carried); ok {
		c.Carried(SourceConfig)
	}
	return nil
}

// OpenLog opens the daemon's log. It is where a `run` daemon writes its startup
// report and its sweep line, and it is the CLI's answer to `>log 2>&1`: the
// process opens its own append-only file, creating its parent directory, so a
// deployment needs no shell redirect to keep a log and an operator needs nobody
// else's tee to see it as it happens.
//
// An empty path returns fallback unchanged: with no configured file the daemon
// logs to its inherited stderr, which is what a terminal and a service manager
// each already collect.
func OpenLog(path string, fallback io.Writer) (io.Writer, func() error, error) {
	if path == "" {
		return fallback, func() error { return nil }, nil
	}
	if err := ValidateLogFile(path); err != nil {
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
