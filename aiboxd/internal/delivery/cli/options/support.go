package options

import (
	"flag"
	"io"
)

// This file is the SHARED SUPPORT every verb package and the root dispatcher
// draw on: the exit-code words, the usage sentinel, the empty flag set, and the
// two helper types the configuration chain names.
//
// It lives in options because options is the one package every verb imports, and
// putting these here is what keeps a verb from importing another verb (or the
// root) just to reach them.

// The process exit codes, identical to cmd/assets'.
//
//	0  the command succeeded
//	1  the command ran and failed (a missing asset, a bad config, a refused bind)
//	2  USAGE: the command line itself was wrong (unknown command, unknown flag)
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
)

// The backend selectors, exported for the verb and backend packages, which must
// name the constant to branch on the mode they were asked for.
const (
	BackendFake = backendFake
	BackendReal = backendReal
)

// gidPolicyEnv is the environment variable consulted when -gid-policy was not
// passed explicitly. A flag wins over it; an unset variable is not an error,
// because an empty value parses to DefaultUserGroupPolicy.
const gidPolicyEnv = "AIBOXD_GID_POLICY"

// GIDPolicyEnvName is the environment variable consulted when -gid-policy was not
// passed explicitly.
func GIDPolicyEnvName() string { return gidPolicyEnv }

// newFlagSet is an empty parse target with its own output, used for help rendering
// and by tests that need a set to register into. It registers NOTHING: every caller
// adds what it needs through the flag registration, so the flags a test parses are
// the flags the binary parses.
func NewFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// SandboxCreateOptions is what `create`'s own flags parse into. It is named by
// sandboxVerbFlags (cli_args.go) and filled by the sandbox group's registration.
type SandboxCreateOptions struct {
	Image  string
	Memory int
	VCPUs  int
	// quiet is -q, registered for list and get where the answer a script wants is
	// the id alone rather than the table.
	Quiet bool
}
