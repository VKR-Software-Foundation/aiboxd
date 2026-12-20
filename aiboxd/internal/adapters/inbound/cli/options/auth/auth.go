package auth

import (
	"fmt"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/dns"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// ResolveGIDPolicy validates the resolved -gid-policy.
func ResolveGIDPolicy(o *model.Options) (kernel.UserGroupPolicy, error) {
	return kernel.ParseUserGroupPolicy(o.GIDPolicy.Raw)
}

// AuthTokenEnvName is the environment variable the credential chain reads when no
// flag is given.
func AuthTokenEnvName() string { return model.AuthTokenEnv }

const authEnabledSummary = "auth=bearer-required"

// AuthEnabledSummary is what the startup line says about auth.
const AuthEnabledSummary = authEnabledSummary

// ResolveAuthToken returns the selected token, refusing when NO source supplied one.
func ResolveAuthToken(o *model.Options) (string, error) {
	if strings.TrimSpace(o.AuthToken.Value) == "" {
		return "", fmt.Errorf("-%s is required (or set %s, or %s in the config file): this API "+
			"creates and drives sandboxes as root, so the daemon will not start without a "+
			"shared bearer token. There is no default and no unauthenticated mode",
			model.AuthTokenFlag, model.AuthTokenEnv, model.AuthTokenFlag)
	}
	return o.AuthToken.Value, nil
}

// ResolveAuthTokenOnlyForAPI applies the requirement only when the API is
// actually being served.
func ResolveAuthTokenOnlyForAPI(o *model.Options, serveAPI bool) error {
	if !serveAPI {
		return nil
	}
	_, err := ResolveAuthToken(o)
	return err
}

// Validate checks the flag VALUES before anything is constructed.
func Validate(o *model.Options) error {
	switch o.Backend {
	case model.BackendFake, model.BackendReal:
	default:
		return fmt.Errorf("-backend=%q is not a backend (want %q or %q)", o.Backend, model.BackendFake, model.BackendReal)
	}
	if o.DNS.IsSet {
		if _, err := dns.ParseDNSList(o.DNS.Raw, dns.OriginOf(o.DNS.Source)); err != nil {
			return err
		}
	}
	if _, err := sandbox.NewMaxSandboxes(o.MaxSandboxes); err != nil {
		return fmt.Errorf("-max-sandboxes: %w", err)
	}
	if o.VMMNoFile < 0 {
		return fmt.Errorf("-vmm-no-file: %d is negative; use 0 to derive it", o.VMMNoFile)
	}
	if o.VMMNoFileCeiling < 0 {
		return fmt.Errorf("-vmm-no-file-ceiling: %d is negative", o.VMMNoFileCeiling)
	}
	return nil
}
