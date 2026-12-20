package config

import (
	"io"

	sharedconfig "aiboxd/internal/shared/config"
)

type carriedValue = sharedconfig.Carried

// OpenLog opens the daemon's log.
func OpenLog(path string, fallback io.Writer) (io.Writer, func() error, error) {
	return sharedconfig.OpenLog(path, fallback)
}

func tableKey(table, key string) string { return sharedconfig.TableKey(table, key) }

func rootKey(key string) string { return sharedconfig.RootKey(key) }

type (
	configDoc   = sharedconfig.Doc
	configValue = sharedconfig.Value
)
