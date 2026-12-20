package daemonverbs

import (
	"io"
	"strings"
)

// Dispatch is one daemon verb by NAME, threaded with the caller's stdin.
//
// The root's dispatch table names a verb's own entry point (CreateCmd and its
// siblings); this is the one-way door for a caller that has a VERB NAME rather
// than a chosen function — the demo harness, and a test that states its argv the
// way an operator types it. Both routes end in the same bodies, so neither can
// answer differently.
func Dispatch(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "FAILED: a daemon verb was dispatched with no argv\n")
		return 2
	}
	rest := args[1:]
	switch args[0] {
	case "create":
		return CreateCmd(rest, stdout, stderr)
	case "list":
		return ListCmd(rest, stdout, stderr)
	case "get":
		return GetCmd(rest, stdout, stderr)
	case "exec":
		return ExecCmd(rest, stdout, stderr)
	case "stop":
		return StopCmd(rest, stdout, stderr)
	case "start":
		return StartCmd(rest, stdout, stderr)
	case "stdin":
		return StdinCmd(rest, stdin, stdout, stderr)
	case "logs":
		return LogsCmd(rest, stdout, stderr)
	case "fs":
		return FSCmd(rest, stdin, stdout, stderr)
	}
	_, _ = io.WriteString(stderr, "FAILED: unknown daemon verb "+args[0]+"\n")
	return 2
}

// splitVerb is args split into the verb name and its own argv.
func splitVerb(args []string) (verb string, rest []string) {
	if len(args) == 0 {
		return "", nil
	}
	return strings.TrimSpace(args[0]), args[1:]
}
