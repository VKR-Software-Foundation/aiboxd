package config

import (
	"encoding/json"
	"io"

	sharedconfig "aiboxd/internal/shared/config"
)

// Doc is one parsed config file.
type Doc = sharedconfig.Doc

// Value is one parsed config value.
type Value = sharedconfig.Value

// KindString, KindInt, KindArray and KindBool are a Value's parsed kinds.
const (
	KindString = sharedconfig.KindString
	KindInt    = sharedconfig.KindInt
	KindArray  = sharedconfig.KindArray
	KindBool   = sharedconfig.KindBool
)

// WriteJSON writes v as one JSON object followed by a newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	return enc.Encode(v)
}
