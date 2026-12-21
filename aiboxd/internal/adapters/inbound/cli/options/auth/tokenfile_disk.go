package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"aiboxd/internal/adapters/inbound/cli/options/model"
)

func writeTokenFile(path string, tok []byte) error {
	dir := filepath.Dir(path)
	_, statErr := os.Stat(dir)
	created := false
	switch {
	case statErr == nil:
		// A pre-existing directory keeps its own mode: it may be a shared or
		// system-managed directory (the unit creates /var/lib/aiboxd 0755).
	case errors.Is(statErr, os.ErrNotExist):
		if err := os.MkdirAll(dir, tokenDirMode); err != nil {
			return fmt.Errorf("create the token directory %s: %w. It holds the daemon's bearer "+
				"token and must be root-owned; run this as root, or set the unit's "+
				"StateDirectory=", dir, err)
		}
		created = true
	default:
		return fmt.Errorf("create the token directory %s: %w. It holds the daemon's bearer "+
			"token and must be root-owned; run this as root, or set the unit's "+
			"StateDirectory=", dir, statErr)
	}
	if created {
		if err := os.Chmod(dir, tokenDirMode); err != nil {
			return fmt.Errorf("set the token directory %s to %04o: %w. It holds the daemon's bearer "+
				"token and must be root-owned; run this as root, or set the unit's "+
				"StateDirectory=", dir, tokenDirMode, err)
		}
	}

	tmp, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return fmt.Errorf("create a temporary file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(tokenFileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("set %s to %04o: %w", tmpName, tokenFileMode, err)
	}
	if _, err := tmp.Write(append(tok, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Link(tmpName, path); err != nil {
		return err
	}
	return syncDir(dir)
}

// syncDir makes the new token file's directory entry durable. Filesystems that
// do not support fsync on a directory report EINVAL or ENOTSUP; the entry is
// still there, so those are not failures.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return err
	}
	return nil
}

func newToken() (string, error) {
	raw := make([]byte, tokenRandBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate a token: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// TokenFileState is what `status` reports about the token file.
type TokenFileState struct {
	path     string
	present  bool
	readable bool
	reason   string
}

func tokenFileStateOf(path string) TokenFileState {
	st := TokenFileState{path: path}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st
		}
		st.reason = err.Error()
		return st
	}
	st.present = true
	if !fi.Mode().IsRegular() {
		st.reason = "not a regular file"
		return st
	}
	f, err := os.Open(path)
	if err != nil {
		st.reason = "not readable as this user"
		return st
	}
	f.Close()
	st.readable = true
	return st
}

// Row is the report's token row.
func (s TokenFileState) Row(src TokenSource) string {
	return s.path + " (" + s.state() + ") " + src.describe()
}

func (s TokenFileState) state() string {
	switch {
	case s.readable:
		return "present, readable"
	case s.present:
		return "present, " + s.reason
	case s.reason != "":
		return "unreadable, " + s.reason
	default:
		return "absent, `run` generates one on the next start"
	}
}

// ResolveObservedToken is `status`'s view of which token the daemon would use.
func ResolveObservedToken(o *model.Options) (TokenSource, TokenFileState) {
	st := tokenFileStateOf(TokenPath(o))
	if src, _ := SelectedToken(o); src != TokenNone {
		return src, st
	}
	if st.readable {
		return TokenFile, st
	}
	return TokenGenerated, st
}

// AuthSummary is the auth field of the startup line.
func AuthSummary(o *model.Options, token string, src TokenSource) string {
	if strings.TrimSpace(token) == "" {
		return authEnabledSummary + " (no token: the API is not served)"
	}
	return authEnabledSummary + " " + src.describe() + " (" + TokenPath(o) + ")"
}
