package daemonverbs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/fs"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/sandbox"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs"
	"io"
)

// This file is the EXPORTED SURFACE of the daemon verbs: one name per verb, so the
// root's dispatch table can name a verb without this package exporting its whole
// argv plumbing.
//
// The bodies are unexported and stay that way. A dispatch table entry is a call,
// not a second implementation; these are the calls.
//
// They are grouped here rather than declared at each body because the surface is
// what a reader of the root needs to see in one place, and because a verb whose
// body moves must not silently lose its entry.

// CreateCmd is `aiboxd create`.
func CreateCmd(args []string, stdout, stderr io.Writer) int {
	return verbs.CreateCmd(args, stdout, stderr)
}

// ListCmd is `aiboxd list`.
func ListCmd(args []string, stdout, stderr io.Writer) int { return verbs.ListCmd(args, stdout, stderr) }

// GetCmd is `aiboxd get`.
func GetCmd(args []string, stdout, stderr io.Writer) int { return verbs.GetCmd(args, stdout, stderr) }

// ExecCmd is `aiboxd exec`.
func ExecCmd(args []string, stdout, stderr io.Writer) int { return verbs.ExecCmd(args, stdout, stderr) }

// StopCmd is `aiboxd stop`.
func StopCmd(args []string, stdout, stderr io.Writer) int { return verbs.StopCmd(args, stdout, stderr) }

// StartCmd is `aiboxd start`.
func StartCmd(args []string, stdout, stderr io.Writer) int {
	return verbs.StartCmd(args, stdout, stderr)
}

// DeleteCmd is `aiboxd delete`.
func DeleteCmd(args []string, stdout, stderr io.Writer) int {
	return verbs.DeleteCmd(args, stdout, stderr)
}

// StdinCmd is `aiboxd stdin`; it reads the caller's stdin.
func StdinCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return verbs.StdinCmd(args, stdin, stdout, stderr)
}

// LogsCmd is `aiboxd logs`.
func LogsCmd(args []string, stdout, stderr io.Writer) int { return verbs.LogsCmd(args, stdout, stderr) }

// FSCmd is `aiboxd fs`.
func FSCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return fs.CmdWithStdin(args, stdin, stdout, stderr)
}

// SandboxCmd is `aiboxd sandbox`.
func SandboxCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return sandbox.CmdWithStdin(args, stdin, stdout, stderr)
}

// Summary is one daemon verb's one-line description.
func Summary(verb string) string { return help.Summary(verb) }

// Usage is one daemon verb's own page.
func Usage(verb string) string { return help.Usage(verb) }

// GroupSummary is the fs group's one-line description.
func GroupSummary() string { return fs.GroupSummary() }

// GroupUsage is `aiboxd fs help`: the group's own page.
func GroupUsage() string { return fs.GroupUsage() }

// SandboxGroupSummary is the sandbox group's one-line description.
func SandboxGroupSummary() string { return sandbox.GroupSummary() }

// SandboxGroupUsage is `aiboxd sandbox help`: the group's own page.
func SandboxGroupUsage() string { return sandbox.GroupUsage() }
