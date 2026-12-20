package options

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// This file is the token's ON-DISK half: generating a credential, writing it with
// the mode a bearer secret needs, and reading or creating it at startup.
//
// It is separate from tokenfile.go (the chain of where a token comes from) because
// the file rules are a security property — atomic, mode 0600, root-owned — and they
// are worth reading without the six-rung precedence in front of them.

// creating the parent directory when it does not exist.
//
// The write is a temporary file plus os.Link: the file appears with its final
// mode and its final content, or not at all. A plain os.WriteFile would leave a
// window in which a reader sees a half-written credential, and would silently
// truncate a file another start just created.
func writeTokenFile(path string, tok []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, tokenDirMode); err != nil {
		return fmt.Errorf("create the token directory %s: %w. It holds the daemon's bearer "+
			"token and must be root-owned; run this as root, or set the unit's "+
			"StateDirectory=", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return fmt.Errorf("create a temporary file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	// Every failure path removes it: a leftover 0600 file named .token-* is not
	// a secret leak, but it is litter in the directory an operator inspects.
	defer os.Remove(tmpName)

	if err := tmp.Chmod(tokenFileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("set %s to %04o: %w", tmpName, tokenFileMode, err)
	}
	// The newline makes the file readable by `read` and by an editor without a
	// "\ No newline at end of file" marker; readers TrimSpace it away.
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
		// os.Link's "exists" is an EEXIST wrapped in a *LinkError; errors.Is
		// unwraps it to fs.ErrExist, which is what the caller tests for.
		return err
	}
	return nil
}

// newToken returns tokenRandBytes of crypto/rand entropy as lowercase hex.
//
// crypto/rand.Read is used directly rather than a PRNG seeded from it: on every
// platform Go supports it is the kernel's CSPRNG, and a seeded stream would be a
// second thing to get wrong for no gain.
func newToken() (string, error) {
	raw := make([]byte, tokenRandBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate a token: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// TokenFileState is what `status` reports about the token file: its path, and
// whether this process can read it. It NEVER reads the value — a status report
// is pasted into bug reports, and the file's path is the fact an operator needs.
//
// It is read-only by construction (a stat and an open-for-read), which is what
// keeps `status` from minting the credential it is reporting on.
type TokenFileState struct {
	path     string
	present  bool
	readable bool
	// reason is why it is not readable, for the report. It never holds content.
	reason string
}

// tokenFileStateOf inspects the token file without creating it.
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

// describe is the report's token row: the file's path, its state, and where the
// daemon's credential would come from. The source is passed in rather than read
// from the struct so the row is built in one place.
func (s TokenFileState) Row(src TokenSource) string {
	return s.path + " (" + s.state() + ") " + src.describe()
}

// state is the file's condition in the few words an operator needs.
func (s TokenFileState) state() string {
	switch {
	case s.readable:
		return "present, readable"
	case s.present:
		return "present, " + s.reason
	default:
		return "absent, `run` generates one on the next start"
	}
}

// resolveObservedToken is `status`'s view of which token the daemon would use:
// the supplied rungs, or which of the file's two states applies. It reads no
// value and writes nothing.
//
// It exists so `status` and `run` cannot disagree about the ORDER of the chain,
// which is the only thing this command is asked. The value itself is never
// needed here, so it is never read.
func (o *Options) ResolveObservedToken() (TokenSource, TokenFileState) {
	st := tokenFileStateOf(DefaultTokenPath())
	if src, _ := o.SelectedToken(); src != TokenNone {
		return src, st
	}
	if st.readable {
		return TokenFile, st
	}
	return TokenGenerated, st
}

// authSummary is the auth field of the startup line: what protects the API, and
// from where — never the value.
//
// It is a function rather than an expression at the call site so there is ONE
// place that could print a secret, and a test asserts against it directly. The
// token FILE's path is printed for the two file-backed sources, because the
// startup line is the only place a generated credential is announced and an
// operator has no other way to find it.
func (o *Options) AuthSummary(token string, src TokenSource) string {
	if strings.TrimSpace(token) == "" {
		return authEnabledSummary + " (no token: the API is not served)"
	}
	return authEnabledSummary + " " + src.describe() + " (" + DefaultTokenPath() + ")"
}
