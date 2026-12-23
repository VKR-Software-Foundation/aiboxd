package write

import (
	"fmt"

	"aiboxd/internal/adapters/outbound/host/install/options"
)

// createRuntimeDirs creates the state, jail and cache directories (mode 0755)
// through the filesystem seam.
func CreateRuntimeDirs(opts *options.Opts) error {
	fs := options.ResolveFS(opts)
	for _, dir := range options.RuntimeDirs(opts) {
		full := opts.Under(dir)
		if err := fs.MkdirAll(full, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", full, err)
		}
	}
	return nil
}
