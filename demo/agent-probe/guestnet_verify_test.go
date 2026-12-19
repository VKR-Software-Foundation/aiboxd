package main

import (
	"strings"
	"testing"
)

// formatGuestDump must make a silent command distinguishable from an
// unexecuted one: every command carries its own exit code and every empty
// answer gets an explicit marker.
func TestFormatGuestDumpMarksSilentCommands(t *testing.T) {
	out := formatGuestDump(guestCommandOutput("ip addr show", 0, "") +
		guestCommandOutput("ip -br addr", 127, "ip: unrecognized option '-br'\n"))

	for _, want := range []string{
		"$ ip addr show  (exit 0)",
		"<no output>",
		"$ ip -br addr  (exit 127)",
		"unrecognized option",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dump %q is missing %q", out, want)
		}
	}
}

// guestCommandOutput renders one command's row the way the guest script does,
// so the formatter tests and the script stay on one shape. itoa is shared from
// guestexec.go so the label row has exactly one producer format.
func guestCommandOutput(cmd string, exit int, out string) string {
	return "$ " + cmd + "  (exit " + itoa(exit) + ")\n" + out
}

// The empty marker must be emitted per command, not once for the whole block:
// a sequence of silent commands yields one marker each, keyed to its command.
func TestFormatGuestDumpEmptyLinesStayPerCommand(t *testing.T) {
	out := formatGuestDump("$ a  (exit 0)\n\n$ b  (exit 0)\n\n")
	got := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "<no output>" {
			got++
		}
	}
	if got != 2 {
		t.Fatalf("dump %q marked %d silent commands, want 2 (one per command)", out, got)
	}
}

// Address observability is a text property, kept separate from reachability so
// the probe can say "cannot tell" instead of "failed".
func TestGuestAddrObservable(t *testing.T) {
	cases := []struct {
		name string
		dump string
		want bool
	}{
		{"iproute2", "$ ip addr show  (exit 0)\n2: eth0: <UP> mtu 1500\n    inet 10.0.0.2/30 scope global eth0\n", true},
		{"busybox", "$ ip -o addr show  (exit 0)\n2: eth0    inet 10.0.0.2/30 brd 10.0.0.3 scope global eth0\n", true},
		{"empty dump", "", false},
		{"no output", "<no output>\n", false},
		{"wrong address", "    inet 10.0.0.9/30 scope global eth0\n", false},
		{"prefix is not 30", "    inet 10.0.0.2/24 scope global eth0\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := guestAddrObservable(c.dump, "10.0.0.2/30"); got != c.want {
				t.Fatalf("guestAddrObservable(%q) = %v, want %v", c.dump, got, c.want)
			}
		})
	}
}

// A /30 must not be confirmed by a longer token that merely starts the same
// way, and the network address ip also prints does not name the host address.
func TestGuestAddrObservableRequiresWholeToken(t *testing.T) {
	if guestAddrObservable("    inet 10.0.0.2/300 scope global eth0\n", "10.0.0.2/30") {
		t.Fatal("a longer token must not confirm the address")
	}
	if guestAddrObservable("    inet 10.0.0.0/30 brd 10.0.0.3 scope global eth0\n", "10.0.0.2/30") {
		t.Fatal("the network address must not confirm the host address")
	}
}
