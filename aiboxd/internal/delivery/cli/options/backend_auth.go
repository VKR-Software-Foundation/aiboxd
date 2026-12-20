package options

import (
	"fmt"
	"strings"

	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/shared/kernel"
)

// This file resolves the two credentials-shaped settings the daemon takes:
// -gid-policy (bound in backend_flags.go) and -auth-token.
//
// It is separate because both are PRECEDENCE rules rather than plain values: a
// token or a policy is chosen from flag, environment and file in one order, and
// the summary an operator reads must not drift from what was actually resolved.

// resolveGIDPolicy validates the resolved -gid-policy. Validation, not selection:
// selection is resolveConfig's, and a value from any source is refused here with
// the same error.
func (o *Options) ResolveGIDPolicy() (kernel.UserGroupPolicy, error) {
	return kernel.ParseUserGroupPolicy(o.gidPolicy.raw)
}

// authTokenEnv is the environment variable consulted when -auth-token was not
// passed explicitly. It is the same precedence shape as AIBOXD_GID_POLICY: the
// variable applies only when neither the flag nor the config file supplied the
// token.
const authTokenEnv = "AIBOXD_AUTH_TOKEN"

// authTokenFlag is the flag name in one constant, so a rename cannot leave a help
// text or an error naming a flag that no longer exists.
const authTokenFlag = "auth-token"

// AuthTokenEnvName is the environment variable the credential chain reads when no
// flag is given, named so a report can say which rung supplied it.
func AuthTokenEnvName() string { return authTokenEnv }

// authEnabledSummary is what the startup line says about auth: that it is on, and
// NOT what the token is. A single constant so the summary cannot drift into
// printing the secret.
const authEnabledSummary = "auth=bearer-required"

// AuthEnabledSummary is what the startup line says about auth: that it is on, and
// never which token is on. It is exported so a verb can print the same sentence.
const AuthEnabledSummary = authEnabledSummary

// resolveAuthToken returns the selected token, refusing when NO source supplied
// one.
//
// The selection itself is resolveConfig's: this method reads the value the chain
// left in o.authToken and refuses only on emptiness. An explicitly EMPTY value is
// refused rather than read as "fall back": an explicit empty flag must not be
// answerable by a config file the operator forgot, and a token of spaces is not a
// credential.
//
// THE WRITE HALF LIVES ELSEWHERE (tokenfile.go): this function only says whether
// a token exists. Resolving the credential from the file, generating one, and
// printing its path is startupToken, which is what `run` calls; a reader that
// returns a string cannot also persist one, and a command that only READS
// (`status`) must be able to ask the same question without writing.
//
// The error NAMES the flag, the variable and the config key in the style of
// requireAsset, and it is returned before a listener exists. It never contains the
// token.
//
// A weak-looking value is deliberately NOT rejected: a length or complexity policy
// here would be a guess about the deployment, and an arbitrary minimum invites
// padding a guessable token rather than generating a real one.
func (o *Options) ResolveAuthToken() (string, error) {
	if strings.TrimSpace(o.authToken.value) == "" {
		return "", fmt.Errorf("-%s is required (or set %s, or %s in the config file): this API "+
			"creates and drives sandboxes as root, so the daemon will not start without a "+
			"shared bearer token. There is no default and no unauthenticated mode",
			authTokenFlag, authTokenEnv, authTokenFlag)
	}
	// The token is returned verbatim: trimming would silently accept a value with
	// leading or trailing space and then compare it against a header that can
	// never carry that space. The check above TRIMS only to decide whether a
	// value was supplied at all.
	return o.authToken.value, nil
}

// resolveAuthTokenOnlyForAPI applies the requirement only when the API is
// actually being served.
//
// `aiboxd run` with no -http runs the CLI demo: it binds no listener, so it has
// nothing to authenticate and demanding a token there would be a lie about what the
// flag protects. The moment a listener is requested, the token is mandatory.
func (o *Options) ResolveAuthTokenOnlyForAPI(serveAPI bool) error {
	if !serveAPI {
		return nil
	}
	_, err := o.ResolveAuthToken()
	return err
}

// validate checks the flag VALUES before anything is constructed, so a bad
// -backend or a missing required path fails startup with the path named rather
// than on the first create.
//
// It deliberately does not touch the filesystem: existence is checked by
// requireAsset, at construction, so this function stays a pure policy check and
// the provisioning tests can call it without a host.
//
// The resolver is NOT checked here: VALIDATING it (and the "nothing usable"
// refusal) needs the host's resolv.conf in the default case, so it has exactly
// one entry point, options.dnsServerList (backend_dns.go), which main calls
// before anything is constructed.
func (o *Options) Validate() error {
	switch o.backend {
	case backendFake, backendReal:
	default:
		return fmt.Errorf("-backend=%q is not a backend (want %q or %q)", o.backend, backendFake, backendReal)
	}
	// THE NAMESERVERS ARE SYNTAX-CHECKED HERE, without touching the host's
	// resolv.conf. The file is a host fact and is read once, in dnsServerList, by
	// the commands that actually need a guest to resolve; but a name the operator
	// TYPED is a command-line fact, and it must be refused on the same line that
	// carries it — including on a `-h` line, where the help policy says the other
	// flags are still parsed and checked. Otherwise `sandbox stop -h -dns=not-an-ip`
	// answers with a page and the bad value is never mentioned.
	if o.dns.set {
		// parseDNSList is the ONE syntax check for a nameserver list, so the flag,
		// the environment and the config file are refused with the same message.
		// Only the list the operator supplied is checked here: deriving from
		// resolv.conf stays a host read and happens in dnsServerList.
		if _, err := parseDNSList(o.dns.raw, originOf(o.dns.source)); err != nil {
			return err
		}
	}
	// The capacity and jailer-budget values are validated HERE and in memory, with
	// no host probe: they are what the operator typed, so a bad one must be
	// reportable on a `-h` line and on a read-only command, where no host fact is
	// read at all. sandbox.NewMaxSandboxes owns the negative-value rule so the app
	// and this flag cannot disagree about it.
	if _, err := sandbox.NewMaxSandboxes(o.maxSandboxes); err != nil {
		return fmt.Errorf("-max-sandboxes: %w", err)
	}
	if o.vmmNoFile < 0 {
		return fmt.Errorf("-vmm-no-file: %d is negative; use 0 to derive it", o.vmmNoFile)
	}
	if o.vmmNoFileCeiling < 0 {
		return fmt.Errorf("-vmm-no-file-ceiling: %d is negative", o.vmmNoFileCeiling)
	}
	return nil
}

// capacityOf is the ONE conversion from the parsed flag to the domain value every
// consumer uses. A second conversion site is how one path ends up enforcing a
