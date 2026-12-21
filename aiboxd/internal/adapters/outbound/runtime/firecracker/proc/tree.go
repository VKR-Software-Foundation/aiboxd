package proc

import (
	"errors"
	"fmt"
	"os"
)

// TruncateForRun creates path if absent and empties it, so a run starts with a
// log that only contains what this run wrote.
func TruncateForRun(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// RemoveJailTree deletes the per-sandbox jail directory. A directory that is
// already gone is success, so Stop stays idempotent.
//
// It removes the SANDBOX directory (<ChrootBase>/<exec-basename>/<id>), not just
// its root, because that is the level holding the ~196 MiB kernel and rootfs
// copies as well as the pid file — the bulk of what leaked.
func RemoveJailTree(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("firecracker: remove jail tree %s: %w", dir, err)
	}
	// RemoveAll is quiet about a path it could not make progress on only in
	// some cases; confirm rather than assume, because a silent leak here is the
	// exact bug this exists to fix.
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("firecracker: jail tree %s still exists after removal", dir)
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("firecracker: jail tree %s: %w", dir, err)
	}
	return nil
}
