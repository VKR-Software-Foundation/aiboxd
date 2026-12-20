package options

import (
	"encoding/json"
	"io"

	"aiboxd/internal/shared/config"
)

// This file re-exports the parsed-config types the `config` and `status`
// commands print. The parsing itself is internal/shared/config's; this is the one
// package every verb imports, so the aliases live here rather than being
// declared again per verb.

// Doc is one parsed config file.
type Doc = config.Doc

// Value is one parsed config value.
type Value = config.Value

// KindString, KindInt, KindArray and KindBool are a Value's parsed kinds.
const (
	KindString = config.KindString
	KindInt    = config.KindInt
	KindArray  = config.KindArray
	KindBool   = config.KindBool
)

// WriteJSON writes v as one JSON object followed by a newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	return enc.Encode(v)
}
