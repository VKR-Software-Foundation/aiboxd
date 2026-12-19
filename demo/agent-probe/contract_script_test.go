package main

import (
	"os"
	"strings"
	"testing"
)

// contract_test.go pins the literal strings the probe prints. This pins the
// other half: that run.sh greps exactly those strings and routes them to the
// intended verdict. Keeping both in one repo is what stops the two drifting.
func TestRunScriptGrepsTheProbeContract(t *testing.T) {
	const runScript = "../jailer-net/run.sh"

	raw, err := os.ReadFile(runScript)
	if err != nil {
		t.Fatalf("read %s: %v", runScript, err)
	}
	script := string(raw)

	for _, want := range []string{
		// STEP4: the address is only PASSed when it was observed.
		`grep -q "M5 OK: guest eth0 carries $GUEST_IP/30" "$PROBE_OUT"`,
		// STEP4 downgrades to a note on the NOTE line instead of failing.
		`grep -q "M5 NOTE: guest address not observable from ip output" "$PROBE_OUT"`,
		// STEP6 stays authoritative and is never downgraded. It matches the
		// ICMP verdict line exactly: anchoring `$` is what keeps it from
		// also matching the TCP line below, so a TCP success alone cannot
		// make the ICMP branch pass.
		`grep -q "M5 OK: guest reaches $HOST_IP$" "$PROBE_OUT"`,
		// STEP6b is the TCP half: a separate verdict that ICMP cannot mask.
		`grep -q "M5 OK: guest reaches $HOST_IP (tcp $PROBE_TCP_PORT)" "$PROBE_OUT"`,
		// A guest without nc must downgrade to a note, not fail the step.
		`grep -q "M5 SKIP: guest has no nc" "$PROBE_OUT"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("%s no longer greps %q; the probe contract and the script disagree", runScript, want)
		}
	}

	// The NOTE branch must not fail the run: it is a `say`, and STEP5/STEP6
	// are the authoritative checks.
	noteIdx := strings.Index(script, `grep -q "M5 NOTE: guest address not observable from ip output"`)
	if noteIdx < 0 {
		t.Fatalf("%s has no NOTE branch", runScript)
	}
	// The NOTE branch runs from the `then` that follows the grep to the next
	// `else` (the contradictory-output branch) or `fi`.
	rest := script[noteIdx:]
	thenIdx := strings.Index(rest, "; then\n")
	if thenIdx < 0 {
		t.Fatalf("%s NOTE branch has no then", runScript)
	}
	branch := rest[thenIdx+len("; then\n"):]
	end := len(branch)
	for _, stop := range []string{"\n\telse\n", "\nelse\n", "\nfi\n"} {
		if i := strings.Index(branch, stop); i >= 0 && i < end {
			end = i
		}
	}
	branch = branch[:end]
	if strings.Contains(branch, "fail ") {
		t.Errorf("%s NOTE branch calls fail; an unobservable address dump must not fail the run:\n%s",
			runScript, branch)
	}
	if !strings.Contains(branch, "say ") {
		t.Errorf("%s NOTE branch does not call say; it must be a note:\n%s", runScript, branch)
	}

	// STEP4 must not demand the address when the NOTE was emitted: the two
	// branches have to be exclusive, so the else-if exists.
	if !strings.Contains(script, `elif grep -q "M5 NOTE: guest address not observable from ip output"`) {
		t.Errorf("%s does not use an elif for the NOTE: the address branch would still fail on a NOTE", runScript)
	}
}

// TestRunScriptBackgroundsTCPListener pins the start mechanism of the STEP 6b
// listener. A listener started in the foreground blocks the caller forever: the
// script sat in `tcplisten_start` with `socat` as its only child, the probe was
// never executed, and the run looked like a guest/probe failure. The pid must
// therefore be captured *inside* the function, where `$!` belongs to the
// backgrounded listener and not to whatever the caller last started.
func TestRunScriptBackgroundsTCPListener(t *testing.T) {
	const runScript = "../jailer-net/run.sh"

	raw, err := os.ReadFile(runScript)
	if err != nil {
		t.Fatalf("read %s: %v", runScript, err)
	}
	script := string(raw)
	body := shellFuncBody(script, "tcplisten_start")
	if body == "" {
		t.Fatalf("%s has no tcplisten_start function", runScript)
	}

	// Every listener invocation must be backgrounded. The line ends with `&`
	// except for an optional trailing comment.
	started := 0
	logical := joinShellContinuations(body)
	for _, line := range strings.Split(logical, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.Contains(trimmed, "ip netns exec") {
			continue
		}
		if !(strings.Contains(trimmed, "socat") || strings.Contains(trimmed, "ncat") ||
			strings.HasSuffix(trimmed, " nc ") || strings.Contains(trimmed, " nc ")) {
			continue
		}
		started++
		code := trimmed
		if i := strings.Index(code, " #"); i >= 0 {
			code = strings.TrimSpace(code[:i])
		}
		if !strings.HasSuffix(code, "&") {
			t.Errorf("%s starts the TCP listener in the foreground, so the run blocks there and the probe never runs: %q",
				runScript, trimmed)
		}
	}
	if started == 0 {
		t.Fatalf("%s has no `ip netns exec ... socat|ncat|nc` listener line inside tcplisten_start; the test would pass vacuously",
			runScript)
	}

	// The pid has to be captured by the function itself.
	if !strings.Contains(body, "TCP_LISTENER_PID=$!") {
		t.Errorf("%s does not assign TCP_LISTENER_PID=$! inside tcplisten_start; the caller's $! is empty or stale",
			runScript)
	}

	// The caller must not clobber what the function set with a bare $!: at that
	// point $! describes the function's own command, not the listener.
	callIdx := strings.Index(script, "tcplisten_start >")
	if callIdx < 0 {
		callIdx = strings.Index(script, "tcplisten_start ")
	}
	if callIdx < 0 {
		t.Fatalf("%s never calls tcplisten_start", runScript)
	}
	caller := script[callIdx:]
	for _, line := range strings.Split(caller, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "TCP_LISTENER_PID=$!;" || trimmed == "TCP_LISTENER_PID=$!" {
			t.Errorf("%s clobbers the listener pid with a bare $! after the call; the function owns that assignment",
				runScript)
			break
		}
	}
}

// shellFuncBody returns the text between `name() {` and the matching closing
// brace. The scripts here are tab-indented, so a `^}` line closes the function.
func shellFuncBody(script, name string) string {
	marker := name + "() {"
	i := strings.Index(script, marker)
	if i < 0 {
		return ""
	}
	rest := script[i+len(marker):]
	for _, stop := range []string{"\n}\n", "\n}"} {
		if j := strings.Index(rest, stop); j >= 0 {
			return rest[:j]
		}
	}
	return ""
}

// joinShellContinuations folds backslash line continuations so a listener
// invocation split across several lines is seen as the single command it is.
func joinShellContinuations(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\\\n", " "), "\\\r\n", " ")
}
