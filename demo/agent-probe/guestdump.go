package main

import (
	"fmt"
	"strings"

	tptypes "kata-agent-probe/internal/kata/protocols"
)

// guestInterfaceDumpCommands is the sequence the guest runs, in order. Each
// variant is asked for because `ip` on alpine is busybox: `-br` and `-o` are
// optional there, and a build that rejects one flag must not hide the rest.
// The sysfs reads work without any ip binary at all.
func guestInterfaceDumpCommands() []string {
	return []string{
		"ip addr show",
		"ip addr show dev eth0",
		"ip -o addr show",
		"ip link show dev eth0",
		"cat /sys/class/net/eth0/address",
		"cat /sys/class/net/eth0/mtu",
		"cat /proc/net/route",
	}
}

// guestInterfaceDumpScript builds the one shell script the guest runs. Every
// command has stdout and stderr merged and reports its own exit code on the
// line immediately after it, so the log can tell "tool missing" from "flag
// rejected" from "ran and printed nothing". Nothing aborts: there is no
// errexit and no `&&`, and the block always ends with `true`.
func guestInterfaceDumpScript() string {
	var b strings.Builder
	for _, cmd := range guestInterfaceDumpCommands() {
		b.WriteString(cmd + " 2>&1\n")
		b.WriteString("printf '$ %s  (exit %s)\\n' \"" + cmd + "\" \"$?\"\n")
	}
	b.WriteString("true\n")
	return b.String()
}

// formatGuestDump renders the guest's raw output under one greppable label.
// The caller keeps the raw text so it can still look for the address in it.
// An empty answer — in full, or for one command inside the block — gets an
// explicit marker, so "silent" can never be mistaken for "not run".
func formatGuestDump(out string) string {
	header := "M5 --- guest interface dump (informational) ---\n"
	if strings.TrimSpace(out) == "" {
		return header + "<no output>\n"
	}
	var b strings.Builder
	b.WriteString(header)
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	b.WriteString(strings.Join(markSilentRows(lines), "\n"))
	b.WriteString("\n")
	return b.String()
}

// markSilentRows replaces blank output lines with an explicit marker and
// inserts one after every `$ <cmd>  (exit N)` row whose command printed
// nothing.
func markSilentRows(lines []string) []string {
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			out = append(out, "<no output>")
			continue
		}
		out = append(out, line)
		if !isDumpCommandRow(line) {
			continue
		}
		if i+1 < len(lines) && !isDumpCommandRow(lines[i+1]) {
			continue
		}
		out = append(out, "<no output>")
	}
	return out
}

// isDumpCommandRow recognises the label line the guest script prints.
func isDumpCommandRow(line string) bool {
	return strings.HasPrefix(line, "$ ") && strings.Contains(line, "  (exit ")
}

// guestAddrObservable reports whether the dump text actually names addr/prefix
// as a whole token. A longer token ("10.0.0.2/300") and ip's network-address
// line ("10.0.0.0/30") both fail to confirm the host address.
func guestAddrObservable(dump, addrPrefix string) bool {
	for _, line := range strings.Split(dump, "\n") {
		for _, f := range strings.Fields(line) {
			if f == addrPrefix {
				return true
			}
		}
	}
	return false
}

// formatGuestInterfaceReply renders the agent's answer to UpdateInterface on
// one line. This is the pre-RPC dump's evidence with the one difference that
// makes it reachable: the RPC itself returns the link the agent resolved and
// configured (name, MAC, MTU, addresses), so the guest's interface identity and
// MTU are visible without needing a container to exec in.
func formatGuestInterfaceReply(iface *tptypes.Interface) string {
	if iface == nil {
		return "M3a agent UpdateInterface reply: (none)"
	}
	return fmt.Sprintf("M3a agent UpdateInterface reply: name=%q device=%q hwAddr=%q mtu=%d addrs=%s",
		iface.GetName(), iface.GetDevice(), iface.GetHwAddr(), iface.GetMtu(), formatIPAddresses(iface.GetIPAddresses()))
}

// printGuestInterfaceReply writes the reply line to stdout.
func printGuestInterfaceReply(iface *tptypes.Interface) {
	fmt.Println(formatGuestInterfaceReply(iface))
}

// formatIPAddresses renders IPAddress entries as address/prefix, which is what
// `ip addr` would show, so the log line reads like the guest state it proxies.
func formatIPAddresses(addrs []*tptypes.IPAddress) string {
	if len(addrs) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		parts = append(parts, fmt.Sprintf("%s/%s", a.GetAddress(), a.GetMask()))
	}
	return strings.Join(parts, ",")
}
