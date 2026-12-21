// Command assets provisions the VM assets `aiboxd -backend=real` needs,
// from nothing: it downloads the two pinned release archives, verifies them,
// extracts the binaries and the kata kernel, and carves the erofs rootfs out
// of the partitioned disk image the kata archive ships.
//
// The subcommand shape follows the systemd/pacman convention rather than a
// pile of boolean flags, because the questions are different: "is my tree
// usable" (status), "are the bytes right" (verify), "make it so" (fetch), and
// "throw it away" (clean). -dir is global and precedes the subcommand, as
// `git -C <dir>` does.
//
// Exit codes match the daemon's discipline: 0 success, 1 failure, 2 usage.
package assets

import (
	"fmt"
	"io"

	"aiboxd/internal/adapters/outbound/host/assets/cli"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// FirecrackerVersion and KataVersion are the pinned versions, for callers outside
// this package. `aiboxd version` reports them and must agree with the release
// whose SHA these pins are attached to; the accessors exist so that agreement is
// a test rather than a comment.
func FirecrackerVersion() string { return fetch.FirecrackerVersion }

func KataVersion() string { return fetch.KataVersion }

// runners binds each verb to its body.
var runners = map[string]func(dir string, rest []string, stdout, stderr io.Writer) int{
	"fetch":  fetch.Run,
	"verify": cmdVerify,
	"status": cmdStatus,
	"clean":  cmdClean,
	"help":   cli.Help,
}

// AssetsGroupUsage is the group's page for the root's dispatch table, which
// lives in another package and needs the page to answer `aiboxd help assets`.
func AssetsGroupUsage() string {
	return cli.Usage()
}

// Assets is `aiboxd assets`: the group's entry point in the root's dispatch
// table. It is exported because the table lives in internal/adapters/inbound/cli/cli.go.
//
// The shape is `aiboxd assets [GLOBAL OPTIONS] VERB [ARGS]`. The verb is the
// first token that is neither a flag nor a flag's value; the group's flags may
// appear on EITHER side of it, because ParseArgs parses before+after as one
// argv. A bare `assets`, and `assets help`, print the group's page.
func Assets(args []string, stdout, stderr io.Writer) int {
	verb, before, after := cli.SplitArgs(args)

	if verb == "" || verb == "help" {
		return assetsHelpPage(verb, before, after, stdout, stderr)
	}
	if !cli.Known(verb) {
		fmt.Fprintf(stderr, "aiboxd: no such assets verb %q\n\n", verb)
		fmt.Fprint(stderr, cli.Usage())
		return cli.ExitUsage
	}

	dir, help, code := cli.ParseArgs(verb, before, after, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, cli.VerbUsage(verb))
		return cli.ExitOK
	}
	if refuseArch(stderr) {
		return 1
	}
	return runners[verb](dir, after, stdout, stderr)
}

// refuseArch prints the host-architecture refusal and reports whether the
// command must stop before planning or touching any asset path.
func refuseArch(stderr io.Writer) bool {
	if err := fetch.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return true
	}
	return false
}

// THE HELP POLICY, the same one the sandbox group states (sandboxverbs/sandbox.go:131):
//
//   - help wins over the sibling flags: `assets clean -h -all=maybe` prints the
//     page, and `assets -h` prints the group's.
//   - but only AFTER the flags written alongside it have been PARSED, so a page
//     is never printed for a command line the parser would reject.
//   - the group's `-h` is answered by the group, because the root's shortcut
//     fires only for a flat command.
//
// A BARE GROUP IS A USAGE ERROR, not a help request. That is the one place this
// group differs from `sandbox`, and it follows the provisioner it replaces: bare
// `assets` did nothing and said so with 2, so a script that forgot the verb
// failed instead of printing a page and reporting success. `assets help` and
// `assets -h` remain the two ways to ask for the page on purpose.
func assetsHelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flags := after
	if verb == "help" && len(flags) > 0 && (flags[0] == "" || flags[0][0] != '-') {
		wantVerb = flags[0]
		flags = flags[1:]
	}

	// The flags beside the page are still checked: same split, same parser, and
	// an unknown flag is a usage error just as it is for a run.
	args := append(append([]string{}, before...), flags...)
	_, helpFlag, code := cli.ParseArgs("", args, nil, stdout, stderr)
	if code >= 0 {
		return code
	}

	// No verb, no -h: nothing was asked for. The page goes to stderr with the
	// usage code, so "I forgot the verb" is distinguishable from "show me the
	// manual" in a script.
	if verb == "" && !helpFlag {
		fmt.Fprint(stderr, cli.Usage())
		return cli.ExitUsage
	}

	if wantVerb != "" {
		if !cli.Known(wantVerb) {
			fmt.Fprintf(stderr, "aiboxd: no such assets verb %q\n\n", wantVerb)
			fmt.Fprint(stderr, cli.Usage())
			return cli.ExitUsage
		}
		fmt.Fprint(stdout, cli.VerbUsage(wantVerb))
		return cli.ExitOK
	}
	fmt.Fprint(stdout, cli.Usage())
	return cli.ExitOK
}
