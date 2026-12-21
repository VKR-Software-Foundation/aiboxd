package auth

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/model"
)

const (
	tokenRandBytes = 32
	tokenFileMode  = 0o600
	tokenDirMode   = 0o700
)

// TokenRandBytes is how much entropy a generated token carries.
const TokenRandBytes = tokenRandBytes

// TokenSource is where the daemon's credential came from.
type TokenSource int

const (
	TokenNone TokenSource = iota
	TokenFlag
	TokenEnv
	TokenConfig
	TokenFile
	TokenGenerated
)

func (s TokenSource) supplied() bool {
	switch s {
	case TokenFlag, TokenEnv, TokenConfig:
		return true
	}
	return false
}

func (s TokenSource) describe() string {
	switch s {
	case TokenFlag:
		return "from -" + model.AuthTokenFlag
	case TokenEnv:
		return "from " + model.AuthTokenEnv
	case TokenConfig:
		return "from the config file"
	case TokenFile:
		return "read from the token file"
	case TokenGenerated:
		return "generated into the token file"
	}
	return "no token configured"
}

// TokenPath is the configured token file: -token-file, AIBOXD_TOKEN_FILE, the
// config file's token-file key, else the built-in default (or the test seam).
func TokenPath(o *model.Options) string {
	if o != nil && strings.TrimSpace(o.TokenFile.Value) != "" {
		return o.TokenFile.Value
	}
	return assets.DefaultTokenPath()
}

// SelectedToken resolves WHICH rung of the chain holds the token.
func SelectedToken(o *model.Options) (TokenSource, string) {
	v := strings.TrimSpace(o.AuthToken.Value)
	if v == "" {
		return TokenNone, ""
	}
	switch o.AuthToken.From.From {
	case model.SourceFlag:
		return TokenFlag, v
	case model.SourceEnv:
		return TokenEnv, v
	case model.SourceConfig:
		return TokenConfig, v
	}
	return TokenFlag, v
}

// ResolveStartupToken is the ONE entry point `run` uses.
func ResolveStartupToken(o *model.Options) (string, TokenSource, error) {
	if o.AuthToken.From.From != model.SourceDefault && strings.TrimSpace(o.AuthToken.Value) == "" {
		if _, err := ResolveAuthToken(o); err != nil {
			return "", TokenNone, err
		}
	}
	if src, tok := SelectedToken(o); src != TokenNone {
		if err := PersistSuppliedToken(o, tok); err != nil {
			return "", TokenNone, err
		}
		return tok, src, nil
	}

	path := TokenPath(o)
	tok, created, err := readOrCreateToken(path)
	if err != nil {
		return "", TokenNone, err
	}
	if created {
		return tok, TokenGenerated, nil
	}
	return tok, TokenFile, nil
}

// PersistSuppliedToken makes a supplied token readable back from the same place
// a generated one is, when there is nothing there yet.
func PersistSuppliedToken(o *model.Options, tok string) error {
	path := TokenPath(o)
	if _, err := os.Lstat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect the token file %s: %w", path, err)
	}
	if err := writeTokenFile(path, []byte(tok)); err != nil {
		return fmt.Errorf("persist the supplied token to %s: %w", path, err)
	}
	return nil
}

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
