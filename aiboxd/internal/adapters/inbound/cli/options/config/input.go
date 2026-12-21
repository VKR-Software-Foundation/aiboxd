package config

import (
	"io"

	sharedconfig "aiboxd/internal/shared/config"
)

// OpenLog opens the daemon's log.
func OpenLog(path string, fallback io.Writer) (io.Writer, func() error, error) {
	return sharedconfig.OpenLog(path, fallback)
}
