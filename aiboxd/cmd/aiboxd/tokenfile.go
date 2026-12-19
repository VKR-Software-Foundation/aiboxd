package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// This file is the daemon's credential: where the bearer token comes from when
// the operator did not supply one.
//
// THE DEFECT IT EXISTS FOR. -auth-token used to be required, so an operator
// invented a token, typed it into /etc/aiboxd/config.toml, and exported the
// same string again for the client. That is a manual two-place paste, and the
// failure mode of getting it wrong is a 401 that says nothing about which of the
// two copies is stale — or, worse, a placeholder ("REPLACE_WITH_64_HEX") left in
// place in both.
//
// THE RULE, in the one order it is implemented:
//
//	flag  >  AIBOXD_AUTH_TOKEN  >  the config file  >  the token file
//
// The first three are the existing chain (config_resolve.go) and are unchanged.
// This file owns the fourth rung: on startup, if the chain left no token, the
// token file is READ when it exists and GENERATED when it does not, and the
// generated value is persisted 0600.
//
// WHY /var/lib/aiboxd/token. It is the unit file's StateDirectory: root-owned,
// systemd-created, beside -chroot-base's default, and it survives a reboot, which
// is the whole point of persisting — a restarted daemon must serve the same
// credential its clients hold. A path derived from the chroot base was the other
// candidate and is worse in one specific way: -chroot-base is a required flag
// with no default, so a token path derived from it would be absent on a host
// whose operator set the flag only in the unit, and the two settings cannot be
// validated independently.
//
// WHAT IS PRINTED. The PATH, never the value. The path is what an operator
// needs (to hand the token to a client), and a value in a log is a value in a
// journal export and a bug report. `status` reports the same path and whether it
// is readable; no command prints the value, so the only way to read it is to read
// the file, which is 0600.
//
// THERE IS NO `token` SUBCOMMAND. Generating is startup's job, the file is 0600
// and named in `status`, and a `token show` would be a second place a secret is
// printed — the one thing this file exists to prevent. The rotation procedure is
// "stop the daemon, remove the file, start it", which needs no new code.

const (
	// tokenRandBytes is how much entropy a generated token carries. It is the
	// sha256 block size, because the counter-mode stream below emits one hash
	// block per step; 96 hex characters is also a length no paste truncates.
	tokenRandBytes = 32

	// tokenFileMode is the token file's permission. A bearer token readable by
	// another local process is not a credential, and 0644 is what an os.WriteFile
	// with an obviously-fine mode produces.
	tokenFileMode = 0o600
	// tokenDirMode is the mode of a state directory this code has to create
	// itself (when the unit's StateDirectory= did not run, e.g. a foreground
	// start as root).
	tokenDirMode = 0o700
)

// tokenSource is where the daemon's credential came from. It is reported as a
// PATH or a phrase, never as a value: it exists so the startup line and `status`
// can answer "which token am I using" without printing one.
type tokenSource int

const (
	tokenSourceNone tokenSource = iota
	tokenSourceFlag
	tokenSourceEnv
	tokenSourceConfig
	tokenSourceFile
	tokenSourceGenerated
)

// supplied reports whether the token came from rungs 1 to 3 (an operator said
// what it is) rather than from the file. A supplied token wins, and does not
// rewrite an existing file.
func (s tokenSource) supplied() bool {
	switch s {
	case tokenSourceFlag, tokenSourceEnv, tokenSourceConfig:
		return true
	}
	return false
}

// describe is the phrase a report uses about the source. It is deliberately
// about the SOURCE, so the same renderer serves every case and there is no
// branch that could be tempted to print the value.
//
// It never names the path: tokenFileState.describe does, in the row beside this
// one, and printing it twice is how the two halves drift apart.
func (s tokenSource) describe() string {
	switch s {
	case tokenSourceFlag:
		return "from -" + authTokenFlag
	case tokenSourceEnv:
		return "from " + authTokenEnv
	case tokenSourceConfig:
		return "from the config file"
	case tokenSourceFile:
		return "read from the token file"
	case tokenSourceGenerated:
		return "generated into the token file"
	}
	return "no token configured"
}

// selectedToken resolves WHICH rung of the chain holds the token, from the
// provenance resolveConfig recorded. It reads no file: the token file is below
// every supplied source, so it is only consulted when nothing above it spoke.
func (o *options) selectedToken() (tokenSource, string) {
	v := strings.TrimSpace(o.authToken.value)
	if v == "" {
		return tokenSourceNone, ""
	}
	switch o.authToken.from.from {
	case sourceFlag:
		return tokenSourceFlag, v
	case sourceEnv:
		return tokenSourceEnv, v
	case sourceConfig:
		return tokenSourceConfig, v
	}
	// A non-empty value whose source is not recorded is still a supplied value,
	// and mis-attributing the rung is a reporting defect, not a security one.
	return tokenSourceFlag, v
}

// startupToken is the ONE entry point `run` uses: it resolves the token, writing
// nothing unless it has to, and returns the source so the startup line can say
// where the credential came from.
//
// It is deliberately not resolveAuthToken: a reader that returns a string cannot
// also persist one, and `status` must ask the same question WITHOUT writing.
// status calls tokenFileState, which only stats.
//
// The generation is atomic-ish in the one way that matters for two daemons
// starting together on one host: the value is written to a temporary file in the
// same directory and linked into place with os.Link, which FAILS when the target
// exists. The loser of that race reads the winner's file instead of overwriting
// it, so the two processes end up serving the same token — which is the property
// every client depends on.
func (o *options) resolveStartupToken() (string, tokenSource, error) {
	// An explicitly EMPTY value from any rung is a refusal, not permission to
	// generate: "I chose the empty token" compares equal to every empty Bearer
	// header, and a supplied-but-empty credential must not be silently answered
	// by a generated one the operator never asked for. The error names the
	// sources in that case, and never a value.
	if o.authToken.from.from != sourceDefault && strings.TrimSpace(o.authToken.value) == "" {
		if _, err := o.resolveAuthToken(); err != nil {
			return "", tokenSourceNone, err
		}
	}
	if src, tok := o.selectedToken(); src != tokenSourceNone {
		// A supplied token wins. The file is created only when it is ABSENT: a
		// supplied token must not rewrite what the operator's file held, or the
		// next start without the flag serves something the file never said.
		if err := o.persistSuppliedToken(tok); err != nil {
			return "", tokenSourceNone, err
		}
		return tok, src, nil
	}

	path := defaultTokenPath()
	tok, created, err := readOrCreateToken(path)
	if err != nil {
		return "", tokenSourceNone, err
	}
	if created {
		return tok, tokenSourceGenerated, nil
	}
	return tok, tokenSourceFile, nil
}

// persistSuppliedToken makes a supplied token readable back from the same place a
// generated one is, when (and only when) there is nothing there yet.
//
// It is a convenience with a security edge, and the edge is why it exists: an
// operator who supplies the token from a unit file still gets a file that
// `status` can name and a client installer can read, so the two shapes of
// deployment do not diverge. An EXISTING file is never touched: its content is
// somebody's credential, and the daemon has no business replacing it because a
// flag was passed this once.
//
// A failure here is NEVER fatal, and the reason is the precedence order: the
// daemon was HANDED a credential, so it can authenticate whether or not a copy
// of it can be kept. Refusing to start because a convenience copy could not be
// written would turn a working deployment into a broken one — which is exactly
// what `make conformance` does, running unprivileged with the token in the
// environment and no /var/lib/aiboxd to write to.
//
// The generation path is the opposite and stays fatal: there the file IS the
// credential, so a file that cannot be written is a token that cannot be
// persisted and will silently change on the next start.
func (o *options) persistSuppliedToken(tok string) error {
	path := defaultTokenPath()
	if _, err := os.Lstat(path); err == nil {
		return nil // exists: not this daemon's to rewrite
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil // unreadable is as good as absent for a best-effort copy
	}
	_ = writeTokenFile(path, []byte(tok))
	return nil
}

// readOrCreateToken reads path, or generates a token and persists it. created
// reports which happened.
func readOrCreateToken(path string) (token string, created bool, err error) {
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if tok == "" {
			return "", false, fmt.Errorf("the token file %s is empty; remove it and restart "+
				"to generate a new one", path)
		}
		return tok, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("read the token file %s: %w. It is created 0600 in a "+
			"root-owned directory; remove it to have the daemon generate a new one", path, err)
	}

	tok, err := newToken()
	if err != nil {
		return "", false, err
	}
	if err := writeTokenFile(path, []byte(tok)); err != nil {
		if errors.Is(err, os.ErrExist) {
			// A concurrent start created it first. Its value is the one every
			// client must be handed, so read that rather than ours.
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return "", false, fmt.Errorf("a concurrent start created %s and it cannot be "+
					"read: %w", path, rerr)
			}
			return strings.TrimSpace(string(b)), false, nil
		}
		return "", false, err
	}
	return tok, true, nil
}

// writeTokenFile writes a token to path with the mode a bearer credential needs,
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

// tokenFileState is what `status` reports about the token file: its path, and
// whether this process can read it. It NEVER reads the value — a status report
// is pasted into bug reports, and the file's path is the fact an operator needs.
//
// It is read-only by construction (a stat and an open-for-read), which is what
// keeps `status` from minting the credential it is reporting on.
type tokenFileState struct {
	path     string
	present  bool
	readable bool
	// reason is why it is not readable, for the report. It never holds content.
	reason string
}

// tokenFileStateOf inspects the token file without creating it.
func tokenFileStateOf(path string) tokenFileState {
	st := tokenFileState{path: path}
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
func (s tokenFileState) row(src tokenSource) string {
	return s.path + " (" + s.state() + ") " + src.describe()
}

// state is the file's condition in the few words an operator needs.
func (s tokenFileState) state() string {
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
func (o *options) resolveObservedToken() (tokenSource, tokenFileState) {
	st := tokenFileStateOf(defaultTokenPath())
	if src, _ := o.selectedToken(); src != tokenSourceNone {
		return src, st
	}
	if st.readable {
		return tokenSourceFile, st
	}
	return tokenSourceGenerated, st
}

// authSummary is the auth field of the startup line: what protects the API, and
// from where — never the value.
//
// It is a function rather than an expression at the call site so there is ONE
// place that could print a secret, and a test asserts against it directly. The
// token FILE's path is printed for the two file-backed sources, because the
// startup line is the only place a generated credential is announced and an
// operator has no other way to find it.
func (o *options) authSummary(token string, src tokenSource) string {
	if strings.TrimSpace(token) == "" {
		return authEnabledSummary + " (no token: the API is not served)"
	}
	return authEnabledSummary + " " + src.describe() + " (" + defaultTokenPath() + ")"
}
