package client

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"syscall"

	wireclient "aiboxd/internal/adapters/outbound/client"
)

// This file is the CLIENT PLUMBING the daemon verbs share: how the daemon is
// dialled, where the credential comes from, and the session the run verbs act
// on.
//
// It is separate from the verbs because the address and the token are one
// contract — a client with its own resolver could disagree with the daemon about
// which port and which credential are in force, which is the bug an operator
// would spend an hour on.

// NewInvocation resolves argv into a client and the verb's arguments.
//
// THE ORDER MATTERS. The positional argument (a NAME, or the command after `--`) is
// lifted FIRST, because the flag package stops at the first positional and
// `aiboxd get sb-7 -json` would otherwise leave -json unparsed. Then the whole
// chain is applied — config file, AIBOXD_*, flags — and only then are the address
// and the credential read from it.
func NewInvocation(verb string, args []string) (*flags.Invocation, error) {
	return NewInvocationWithConfigPath(verb, args, options.DefaultConfigPath())
}

// NewInvocationWithConfigPath is NewInvocation with an explicit default config
// path. An empty defaultConfigPath disables discovery.
func NewInvocationWithConfigPath(verb string, args []string, defaultConfigPath string) (*flags.Invocation, error) {
	// The probe is the verb's PAGE: the daemon's flags plus the verb's own, so a
	// positional splitter that walks the flags knows every bool/non-bool flag the
	// parser will later meet (a new bool flag must not swallow the next token as
	// its value, and a new value flag must).
	probe := flags.FlagSet(verb)

	var positional []string
	switch verb {
	case "exec", "sandbox exec":
		// The verb key names the full path after `aiboxd`, so the top-level exec
		// and the sandbox group's exec each quote their own spelling.
		name, argv, head, err := options.SplitExecArgsWithFlags(args, verb, probe,
			"aiboxd "+verb, "aiboxd "+verb+" NAME -- CMD [ARG...]")
		if err != nil {
			return nil, err
		}
		if name != "" {
			positional = append([]string{name}, argv...)
		}
		args = head
	case "get", "stop", "start", "delete",
		"sandbox inspect", "sandbox get", "sandbox stop", "sandbox start", "sandbox delete":
		names, rest := options.SplitNameArg(args, probe)
		positional = names
		args = rest
	case "stdin", "logs", "fs write", "fs read", "fs mkdir",
		"sandbox stdin", "sandbox logs":
		// Two positionals: NAME and then CMDID (stdin, logs) or PATH (fs write,
		// fs read, fs mkdir). splitNameArg is run twice against the same probe so
		// flags may sit anywhere around either.
		names, rest := options.SplitNameArg(args, probe)
		positional = names
		args = rest
		if len(names) == 1 {
			second, rest2 := options.SplitNameArg(args, probe)
			if len(second) > 0 {
				positional = append(positional, second...)
				args = rest2
			}
		}
	}

	rootArgs, verbArgs := options.SplitRootConfig(args)
	rootArgs = options.ApplyDefaultConfig(rootArgs, defaultConfigPath)
	verbSet := &flags.Flags{}
	opts, _, _, err := options.ResolveConfigWith(rootArgs, verbArgs, nil, flags.Shadow(verb),
		func(fs *flag.FlagSet) *options.SandboxVerbFlags {
			flags.Register(fs, verb, verbSet)
			return &options.SandboxVerbFlags{}
		})
	if err != nil {
		return nil, err
	}

	// A page is answered only after the flags beside it have been parsed and the
	// chain applied, which is the group's policy: a page printed for an argv that
	// does not parse teaches that a typo is harmless.
	if verbSet.Help {
		return &flags.Invocation{Verb: verb, Flags: verbSet, Args: positional}, nil
	}

	// A NAME that is missing, empty or all whitespace is a command-line mistake.
	// It is refused HERE, before the credential is read and the client is built,
	// so an empty name can never become a request for /v2/sandboxes/ and the
	// operator gets the verb's usage sentence instead of a router 404.
	if usage := nameUsage(verb); usage != "" {
		if len(positional) == 0 || strings.TrimSpace(positional[0]) == "" {
			return nil, options.UsageErr(errors.New(usage))
		}
	}

	addr, token, tokenPath, err := DialTarget(opts)
	if err != nil {
		return nil, err
	}
	return &flags.Invocation{
		Verb:      verb,
		Client:    wireclient.New(addr, token, wireclient.Options{}),
		Flags:     verbSet,
		Args:      positional,
		TokenPath: tokenPath,
	}, nil
}

// nameUsage returns the synopsis a NAME-taking verb prints when its NAME is
// missing or blank, or "" for a verb that takes no sandbox NAME.
func nameUsage(verb string) string {
	switch verb {
	case "get", "stop", "start", "delete",
		"sandbox inspect", "sandbox get", "sandbox stop", "sandbox start", "sandbox delete":
		return "aiboxd " + verb + " NAME"
	case "exec", "sandbox exec":
		return "aiboxd " + verb + " NAME -- CMD [ARG...]"
	case "stdin", "logs", "sandbox stdin", "sandbox logs":
		return "aiboxd " + verb + " NAME CMDID"
	case "fs write", "fs read", "fs mkdir":
		return "aiboxd " + verb + " NAME PATH"
	}
	return ""
}

// PresentError translates an error for the operator. Daemon domain codes stay
// as `code: message` — they are the vocabulary operators and scripts branch on
// — while transport/protocol failures (a router 404, a non-envelope HTTP
// status, a refused connection) become plain sentences instead of leaking
// URLs, HTTP methods or `http_<status>` codes.
func PresentError(err error) error {
	if err == nil || errors.Is(err, options.ErrUsage) {
		return err
	}
	if msg, ok := presentTransportError(err); ok {
		return errors.New(msg)
	}
	return err
}

func presentTransportError(err error) (string, bool) {
	var apiErr *wireclient.Error
	if errors.As(err, &apiErr) {
		if isProtocolCode(apiErr) {
			return "daemon rejected the request", true
		}
		return "", false
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		host := urlErr.URL
		if u, perr := url.Parse(urlErr.URL); perr == nil && u.Host != "" {
			host = u.Host
		}
		reason := "connection failed"
		switch {
		case errors.Is(urlErr.Err, syscall.ECONNREFUSED):
			reason = "connection refused"
		case errors.Is(urlErr.Err, context.DeadlineExceeded):
			reason = "timed out"
		}
		return fmt.Sprintf("daemon unavailable at %s: %s", host, reason), true
	}
	return "", false
}

// isProtocolCode reports whether a wire error names the HTTP/router plumbing
// rather than a daemon domain refusal.
//
// IT KEYS ON FACTS ONLY THE PLUMBING PRODUCES. `http_` codes are synthesised by
// the client for a status it could not parse; "no route for M P" and "M is not
// allowed on P" are the router's own 404/405 message shapes (router.go:150,148).
// A bare code is NOT such a fact: not_found, method_not_allowed and
// not_implemented are also handler vocabulary — the unbound fake routes refuse
// with not_implemented — so matching the code alone would throw away the
// operator's only clue about which refusal happened.
func isProtocolCode(e *wireclient.Error) bool {
	return strings.HasPrefix(e.Code, "http_") ||
		strings.Contains(e.Message, "no route for ") ||
		strings.Contains(e.Message, " is not allowed on ")
}

// DialTarget reads the address and the credential out of the resolved
// options.
//
// THE ADDRESS DEFAULTS TO THE DAEMON'S STANDARD ONE. The chain is -http, then
// AIBOXD_HTTP, then the config file's `http`, then DefaultAddr — the address
// the example config and the unit use — so `aiboxd list` against the installed
// service needs no flag and no environment. (Only these verbs take the default;
// `run` treats an empty -http as "do not serve".)
//
// The token goes to whatever LISTENS at the resolved address, the default
// included, so a process that binds 127.0.0.1:8081 while the daemon is down
// receives the client's credential.
//
// THE CREDENTIAL ORDER IS THE DAEMON'S: a supplied source (flag, environment,
// config file) wins, and with none of them the token FILE is read — the same file
// `run` generates and `status` reports. selectedToken IS that decision rather than
// a second copy of it, so a token the daemon generated is the one the client
// presents with no flag passed.
//
// The refusal names the sources, because "unauthorized" sends an operator looking
// at the wrong thing when the real fault is a stale copy.
func DialTarget(opts *options.Options) (addr, token, tokenPath string, err error) {
	addr = strings.TrimSpace(opts.HTTPAddr())
	if addr == "" {
		addr = DefaultAddr
	}
	tokenPath = opts.TokenPath()
	if src, supplied := opts.SelectedToken(); src != options.TokenNone {
		return addr, supplied, tokenPath, nil
	}
	fileToken, fileErr := ReadTokenFile(tokenPath)
	if fileErr != nil {
		return "", "", "", fmt.Errorf("no bearer token: pass -%s, set %s, put `%s = ` in the "+
			"config file, or let `aiboxd run` generate the token file %s (%v)",
			options.AuthTokenFlagName(), options.AuthTokenEnvName(), options.AuthTokenFlagName(), tokenPath, fileErr)
	}
	return addr, fileToken, tokenPath, nil
}

// DefaultAddr is the address the daemon-client verbs dial when neither the
// flag, the variable nor the config file names one: the port the example config
// and the unit use (`contrib/aiboxd.service`).
const DefaultAddr = "127.0.0.1:8081"

// ReadTokenFile reads a generated token. `run` writes it 0600, one value;
// this only READS, because a client must never mint a credential — a client that
// generated one would present a token no daemon accepts and report it as a 401.
func ReadTokenFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return tok, nil
}

// WithCredentialHint wraps a rejected-credential error with the chain that was
// tried, so the operator is sent to the file the DAEMON is serving.
//
// errors.Is(err, &wireclient.Error{Code: wireclient.CodeUnauthorized}) still
// matches through the wrap, and the daemon's own message survives inside it.
func WithCredentialHint(err error, tokenPath string) error {
	if err == nil {
		return nil
	}
	if !errors.Is(err, &wireclient.Error{Code: wireclient.CodeUnauthorized}) {
		return err
	}
	return fmt.Errorf("%w\nThe daemon accepts its own credential: -%s, then %s, then the "+
		"config file, and a generated one in %s. Compare against that file",
		err, options.AuthTokenFlagName(), options.AuthTokenEnvName(), tokenPath)
}

// CurrentSession resolves a sandbox NAME to its CURRENT session id, which is what
// every session route is addressed with.
//
// The session id is not the sandbox's name: the routes take `sessions/{sessionID}`
// (command.go, fs_read_mkdir.go), and the id is minted per
// sandbox. A sandbox with no current session has nothing to address, and the two
// failures are told apart so an operator gets the file to look at (the credential
// hint) or the fact to act on (no session).
func CurrentSession(ctx context.Context, inv *flags.Invocation, name string) (string, error) {
	sb, err := inv.Client.Get(ctx, name)
	if err != nil {
		return "", WithCredentialHint(err, inv.TokenPath)
	}
	if sb.CurrentSessionID == "" {
		return "", fmt.Errorf("sandbox %s has no current session, so there is nothing to "+
			"address", name)
	}
	return sb.CurrentSessionID, nil
}
