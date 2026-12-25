package configwrite

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
	installopts "aiboxd/internal/adapters/outbound/host/install/options"
)

// This file is `aiboxd config set|get|unset|keys`: edit ONE key of an existing
// config file in place, and say whether the running daemon needs a restart or
// just a reload.
//
// It is a SIBLING of configcmd, not a change to it: `aiboxd config <path>` keeps
// validating a file read-only and printing its parsed values, byte for byte as
// before. The editing verbs live here because they write, and a command whose
// default is "write" should not also be the command an operator reaches for to
// check a file.
//
// The file is NEVER created. `-config <path>` is a promise about where the
// configuration lives; a `set` that silently materialised a one-key file would
// produce a daemon that starts on defaults with the operator's intended value
// buried in a file they did not have.

// DefaultPath is the unit's config file, the path ExecStart names.
const DefaultPath = "/etc/aiboxd/config.toml"

// Class is one key's reload classification, in the operator's words.
type Class int

// The two classes. Both print as the line a successful `set` emits.
const (
	// ClassReload means a SIGHUP of the running daemon picks the value up.
	ClassReload Class = iota
	// ClassRestart means the value is baked into startup state, so the process
	// has to come down.
	ClassRestart
)

// String is the line a successful `set` prints for this class.
func (c Class) String() string {
	if c == ClassReload {
		return "reload will apply"
	}
	return "restart required"
}

// reloadable is the daemon's reloadable key set, from daemonrun/reload.go: each
// is consumed per request or per new sandbox, so replacing it is a store update.
var reloadable = map[string]bool{
	"max-sandboxes":       true,
	"auth-token":          true,
	"dns":                 true,
	"vmm-no-file":         true,
	"vmm-no-file-ceiling": true,
}

// restartRequired is the key set baked into a listener, a jail root, an asset
// tree or a process identity at startup, so a change needs the process down.
var restartRequired = map[string]bool{
	"backend":          true,
	"chroot-base":      true,
	"cache-dir":        true,
	"assets-dir":       true,
	"http":             true,
	"netns-dir":        true,
	"firewall-backend": true,
	"vmm-uid":          true,
	"vmm-gid":          true,
}

// ClassOf classifies one key. A key in neither table is read at startup and is
// not tracked by the reload, which needs a restart like the rest.
func ClassOf(key string) Class {
	if reloadable[key] {
		return ClassReload
	}
	return ClassRestart
}

// errNotExist is the refusal every verb shares: a missing file is never made.
func errNotExist(path string) error {
	return errors.New(path + " does not exist; config never creates one")
}

// Run is the entry point without a systemd seam: the real systemctl.
func Run(args []string, stdout, stderr io.Writer) int {
	return RunWith(args, stdout, stderr, nil)
}

// RunWith is Run with an install Opts carrying the systemd seam. A nil opts (or
// a nil Systemd on it) means the real systemctl.
//
// It is the verbs' half of `aiboxd config`, called by configcmd's router once it
// has decided the first argument IS one of set|get|unset|keys. args is the argv
// after the command name, with the root's -config already among it.
func RunWith(args []string, stdout, stderr io.Writer, opts *installopts.Opts) int {
	if opts == nil {
		opts = &installopts.Opts{}
	}
	rootArgs, argv := options.SplitRootConfig(args)
	// The verb is the first POSITIONAL, because -json may precede it:
	// `config -json set k v` and `config set -json k v` are the same command.
	verb, rest := "", argv
	for i, a := range argv {
		if strings.HasPrefix(a, "-") && a != "-" {
			continue
		}
		verb = a
		rest = append(append([]string{}, argv[:i]...), argv[i+1:]...)
		break
	}
	// A help request prints the VERB's page, so `config set -h` documents set.
	for _, a := range argv {
		if a == "-h" || a == "-help" || a == "--help" {
			fmt.Fprint(stdout, VerbUsage(verb))
			return options.ExitOK
		}
	}
	if !IsVerb(verb) {
		return options.ExitFor(stderr, options.UsageErr(fmt.Errorf(
			"unknown verb %q; config takes set, get, unset or keys", verb)))
	}
	root, err := options.ParseRootFlag(rootArgs)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	path := root.ConfigPath()
	if path == "" {
		path = DefaultPath
	}
	switch verb {
	case "set":
		return runSet(&path, rest, stdout, stderr, opts)
	case "get":
		return runGet(&path, rest, stdout, stderr)
	case "unset":
		return runUnset(&path, rest, stdout, stderr)
	default:
		return runKeys(&path, rest, stdout, stderr)
	}
}
