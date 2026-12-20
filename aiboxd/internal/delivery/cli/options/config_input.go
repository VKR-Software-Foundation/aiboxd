package options

import (
	"io"

	"aiboxd/internal/shared/config"
)

// This file is the SOURCE-CARRYING FLAG VALUE: the shared string flag that
// remembers whether it was SET and by which source, plus the source vocabulary it
// reports in.
//
// It is separate from config.go (the chain) because it is used by -http, whose
// empty value is a meaningful request, and by every path flag whose "was a root
// supplied" decides how it is resolved.

// carriedValue is implemented by every flag.Value in this package that has to
// remember its source. A plain string flag does not: its source is only ever a
// flag argument or the config file, and the config is applied before the flags are
// parsed, so the flag overwrites blindly and whatever is left is the file's.
type carriedValue = config.Carried

// provided records provenance with the precedence as its ordering.
type provided struct{ from source }

func (p *provided) take(s source) {
	if s >= p.from {
		p.from = s
	}
}

// inputValue is the shared string flag that remembers whether it was SET and by
// which source. It is used for -http, whose empty value is a meaningful request
// ("run the demo, serve nothing"), and for every path flag whose "was a root
// supplied" decides how it is resolved.
//
// The precedence rule lives in config.SourceValue; this keeps the field names the
// rest of the binary reads.
type inputValue struct {
	value string
	from  provided
}

func (v *inputValue) String() string { return v.value }

// Set is the flag's parser AND the flag-source writer.
func (v *inputValue) Set(s string) error {
	v.value = s
	v.from.take(sourceFlag)
	return nil
}

// Get makes isIntFlag see a string.
func (v *inputValue) Get() any { return v.value }

// set is the write a non-flag source makes, recording that source.
func (v *inputValue) set(s string, from source) {
	v.value = s
	v.from.take(from)
}

func (v *inputValue) Carried(s source) { v.from.from = s }

// openLog opens the daemon's log. See config.OpenLog.
func OpenLog(path string, fallback io.Writer) (io.Writer, func() error, error) {
	return config.OpenLog(path, fallback)
}

// tableKey and rootKey keep the names the report code reads.
func tableKey(table, key string) string { return config.TableKey(table, key) }

func rootKey(key string) string { return config.RootKey(key) }

// configDoc and configValue are the parsed file and one of its values; the report
// in configdoc.go reads them, and the parsing itself is internal/shared/config's.
type (
	configDoc   = config.Doc
	configValue = config.Value
)

// --- source tracking ---------------------------------------------------------

// source is where a resolved value came from. It is recorded rather than inferred,
// because "flag > env > config > default" has to be answerable per key, and a value
// equal to a default is not evidence of anything.
type source = config.Source

const (
	sourceDefault = config.SourceDefault
	sourceConfig  = config.SourceConfig
	sourceEnv     = config.SourceEnv
	sourceFlag    = config.SourceFlag
)
