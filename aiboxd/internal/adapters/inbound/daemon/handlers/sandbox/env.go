package sandbox

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	domainsandbox "aiboxd/internal/domain/sandbox"
)

// validateCreateEnv refuses any env KEY outside [A-Za-z_][A-Za-z0-9_]*.
//
// The OCI spec joins KEY=VALUE verbatim, so a key carrying '=', NUL, whitespace
// or a control character would corrupt the container environment. Values are
// NOT validated: the entry splits at the first '=', so a value may hold '=',
// spaces and newlines. The key rule has one owner in the domain (ValidateEnv);
// the handler only translates its refusal into the 400 envelope.
func validateCreateEnv(env map[string]string) error {
	if err := domainsandbox.ValidateEnv(env); err != nil {
		return httpx.Errorf(httpx.CodeBadRequest,
			"env key is invalid: keys must match [A-Za-z_][A-Za-z0-9_]*: %v", err)
	}
	return nil
}
