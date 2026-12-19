package domain

import (
	"strconv"
	"strings"
)

// sessionIDPrefix is the wire prefix every session id carries. It is part of
// the wire contract, not a local choice: the SDK passes the id it was given
// back to the session routes (api-client.js:230-240), so it must be stable.
const sessionIDPrefix = "sess_"

// SessionID renders the wire session id for a sandbox's epoch.
//
// Epoch 1 is the bare form, "sess_<id>", and every later epoch appends the
// epoch: "sess_<id>_<n>". The bare form is kept for the first boot because an
// SDK client that has never resumed must see the id it always saw; the suffix
// then distinguishes a resumed boot from the one before it.
//
// This is unambiguous because SandboxIDCharset (sandbox.go) contains no '_':
// the last '_' in a session id is always the epoch separator, so an id can
// never be read as an epoch suffix. Sandbox ids are validated before they
// reach here, so that property holds by construction rather than by hope.
func SessionID(sandboxID string, epoch int) string {
	if epoch <= 1 {
		return sessionIDPrefix + sandboxID
	}
	return sessionIDPrefix + sandboxID + "_" + strconv.Itoa(epoch)
}

// ParseSessionID is the inverse of SessionID, and it is STRICT: it accepts only
// what SessionID can produce, so a value that round-trips is a value that names
// one boot of one sandbox.
//
// Refused, deliberately: an empty id, epoch 0 or a negative one, a leading
// zero ("_01" would be a second spelling of "_1"), a non-decimal suffix, the
// bare epoch-1 suffix ("sess_x_1", which SessionID never emits), and a second
// separator.
func ParseSessionID(sessionID string) (sandboxID string, epoch int, ok bool) {
	if !strings.HasPrefix(sessionID, sessionIDPrefix) {
		return "", 0, false
	}
	rest := sessionID[len(sessionIDPrefix):]
	if rest == "" {
		return "", 0, false
	}
	i := strings.LastIndexByte(rest, '_')
	if i < 0 {
		// The bare form. Refused when the sandbox id itself is not one, so a
		// parse failure and a validation failure are the same verdict and the
		// caller cannot act on an id the aggregate would reject.
		if validateID(rest) != nil {
			return "", 0, false
		}
		return rest, 1, true
	}
	id, suffix := rest[:i], rest[i+1:]
	if id == "" || suffix == "" {
		return "", 0, false
	}
	// The id half must be a sandbox id. That is what makes the split
	// unambiguous even for a malformed input like "sess_x_9_9": 'x_9' is not an
	// id, so the value is refused rather than read as one.
	if validateID(id) != nil {
		return "", 0, false
	}
	// strconv.Atoi accepts a sign and an empty string is refused below; the
	// digit check is what makes "01"/"+1"/"1a" invalid rather than clever.
	for j := 0; j < len(suffix); j++ {
		if suffix[j] < '0' || suffix[j] > '9' {
			return "", 0, false
		}
	}
	if len(suffix) > 1 && suffix[0] == '0' {
		return "", 0, false
	}
	n, err := strconv.Atoi(suffix)
	if err != nil {
		// Overflow: a number too large to be an epoch this process minted.
		return "", 0, false
	}
	if n < 2 {
		// Epoch 1 is the bare form; an explicit "_1" is not something
		// SessionID emits, so it is not something ParseSessionID accepts.
		return "", 0, false
	}
	return id, n, true
}
