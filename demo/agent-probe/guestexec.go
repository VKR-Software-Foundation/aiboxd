package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	agentgrpc "kata-agent-probe/internal/kata/protocols/grpc"
)

// guestExecTimeout bounds one guest command. Without it a hanging probe (a
// dropped SYN, a stuck ARP) holds the whole run until run.sh's outer `timeout`
// fires, and the output that would have explained it is lost.
const guestExecTimeout = 10 * time.Second

// guestExecOutput is what one guest command produced. stdout and stderr are
// captured separately and then printed under distinct labels: the previous
// probe read only stdout, which is why three failing pings looked like three
// silent successes.
type guestExecOutput struct {
	stdout   string
	stderr   string
	exit     int
	timedOut bool
}

// execScript builds the shell script for a sequence of guest commands. Every
// command has stderr merged into stdout and reports its own exit status on the
// line after it, exactly like the interface dump, so "tool missing", "flag
// rejected", "permission denied" and "ran and printed nothing" are all
// distinguishable in the log. Nothing aborts: no errexit, no `&&`.
func execScript(cmds []string) string {
	var b strings.Builder
	for _, cmd := range cmds {
		b.WriteString(cmd + " 2>&1\n")
		b.WriteString("printf '" + guestLabelFormat + "' \"" + cmd + "\" \"$?\"\n")
	}
	b.WriteString("true\n")
	return b.String()
}

// guestLabelFormat is the one row shape shared by execScript, the interface
// dump and formatGuestExec. Keeping it in one place is what stops the label
// the writers emit and the label the formatters recognise from drifting.
const guestLabelFormat = "$ %s  (exit %s)\\n"

// guestLabelPrefix/suffix let the formatters recognise that row.
const (
	guestLabelPrefix = "$ "
	guestLabelSuffix = "  (exit "
)

// formatGuestExec renders one guest command under the M5 `$ <cmd>` label,
// printing stdout and stderr under distinct labels and naming a timeout
// explicitly. A command that was killed never reports an exit status of its
// own, so it must never be rendered as if it had one.
func formatGuestExec(cmd string, out guestExecOutput, timedOut bool, exit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "M5 $ %s", cmd)
	if timedOut {
		b.WriteString("  (killed: timeout)\n")
	} else {
		fmt.Fprintf(&b, "  (exit %s)\n", itoa(exit))
	}
	if strings.TrimSpace(out.stdout) == "" {
		b.WriteString("<no output>\n")
	} else {
		b.WriteString(ensureTrailingNewline(out.stdout))
	}
	if strings.TrimSpace(out.stderr) != "" {
		b.WriteString("stderr: " + ensureTrailingNewline(out.stderr))
	}
	return b.String()
}

func ensureTrailingNewline(s string) string {
	if strings.HasSuffix(s, "\n") {
		return s
	}
	return s + "\n"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}

// runInGuest runs one shell script in an already-started container and returns
// the combined stdout+stderr. This is the single place a guest command is
// executed: nothing else may call ExecProcess/ReadStdout/ReadStderr on its own,
// which is how stderr gets dropped.
//
// The agent multiplexes a process's two streams onto two separate vsock-backed
// fds, so both are drained; the command already merged stderr into stdout
// inside the guest as well, so any diagnostic has two independent paths into
// this log instead of none.
func runInGuest(ctx context.Context, agent agentgrpc.AgentServiceService, execID, script string) (string, error) {
	req := &agentgrpc.ExecProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Process:     buildExecProcess("/bin/sh", []string{"-c", script}),
	}
	if _, err := agent.ExecProcess(ctx, req); err != nil {
		return "", fmt.Errorf("ExecProcess: %w", err)
	}

	var stdout, stderr strings.Builder
	collect := func(read readFunc, into *strings.Builder) error {
		for i := 0; i < 256; i++ {
			r, err := read(ctx, &agentgrpc.ReadStreamRequest{
				ContainerId: containerID, ExecId: execID, Len: 4096,
			})
			if err != nil || len(r.GetData()) == 0 {
				return nil
			}
			into.Write(r.GetData())
		}
		return nil
	}
	if err := collect(agent.ReadStdout, &stdout); err != nil {
		return stdout.String() + stderr.String(), err
	}
	if err := collect(agent.ReadStderr, &stderr); err != nil {
		return stdout.String() + stderr.String(), err
	}

	if _, err := agent.WaitProcess(ctx, &agentgrpc.WaitProcessRequest{
		ContainerId: containerID, ExecId: execID,
	}); err != nil {
		return stdout.String() + stderr.String(), fmt.Errorf("WaitProcess: %w", err)
	}
	if stderr.Len() > 0 {
		return stdout.String() + "\nstderr: " + stderr.String(), nil
	}
	return stdout.String(), nil
}

// runGuestCommand runs one guest command through runInGuest and returns what it
// printed, whether it was killed by the per-command timeout, and its exit
// status. The exit status is read from the last `$ <cmd>  (exit N)` row the
// guest itself printed, because that is the one value the RPC round trip
// cannot lose or mislabel.
func runGuestCommand(ctx context.Context, agent agentgrpc.AgentServiceService, execID, script string) (guestExecOutput, error) {
	out := guestExecOutput{}
	cmdCtx, cancel := context.WithTimeout(ctx, guestExecTimeout)
	defer cancel()

	raw, err := runInGuest(cmdCtx, agent, execID, script)
	out.stdout = raw
	if err != nil && cmdCtx.Err() != nil {
		out.timedOut = true
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if code, ok := lastExitCode(raw); ok {
		out.exit = code
	}
	return out, nil
}

// guestCommandScript runs one command through execScript, so its exit status
// survives even when the command itself produces no output of its own.
func guestCommandScript(cmd string) string {
	return execScript([]string{cmd})
}

// lastExitCode reads the exit status the guest printed on its own label row.
func lastExitCode(out string) (int, bool) {
	code := 0
	found := false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !isDumpCommandRow(line) {
			continue
		}
		i := strings.LastIndex(line, guestLabelSuffix)
		if i < 0 {
			continue
		}
		rest := line[i+len(guestLabelSuffix):]
		rest = strings.TrimSuffix(rest, ")")
		n := 0
		for _, r := range rest {
			if r < '0' || r > '9' {
				n = -1
				break
			}
			n = n*10 + int(r-'0')
		}
		if n >= 0 {
			code = n
			found = true
		}
	}
	return code, found
}
