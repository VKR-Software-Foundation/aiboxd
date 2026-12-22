// Package testkit holds the fakes the network slice's tests share: a recording
// runner that answers the host the way a real one does, and the fixtures that
// teach it the handful of answers Egress depends on.
//
// It is TEST-ONLY by contract. No production file in this slice may import it;
// internal/adapters/outbound/network/tests/imports_test.go fails the build if one does.
package testkit

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// ErrNoOpinion makes a response func say "not my command". It is the sentinel a
// chained responder returns to fall through to the next layer, and the default a
// test uses where a fixture has nothing to say.
var ErrNoOpinion = errors.New("no opinion")

// ErrAbsent is what the runner's default answers for a presence probe: the rule
// is not there. It is worded like iptables' own "Bad rule" so a production code
// path that inspects the message recognises it as absence.
var ErrAbsent = errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")

// Cmd is one recorded invocation.
type Cmd struct {
	Name string
	Args []string
}

// Line is the invocation as one shell-shaped line, which is what most
// assertions compare against.
func (c Cmd) Line() string { return c.Name + " " + strings.Join(c.Args, " ") }

// Runner stands in for the real command runner. It fails the seam's only job
// if it is never asked anything, so a test that asserts on an empty sequence
// cannot pass by accident.
//
// THE DEFAULT IS A CLEAN HOST: a `-C` presence probe on nat POSTROUTING or on
// the FORWARD chain answers ABSENT (non-zero) unless a fixture explicitly says
// otherwise, by tracking the inserts it has seen or by setting Respond.
//
// WHY ABSENT AND NOT SUCCESS. A default of success is the single answer that
// makes a presence check VACUOUS: `-C` "succeeds", so AddMasquerade and
// AddForwardAccept correctly emit no `-A`/`-I`, and every test asserting a rule
// was installed reads as a code defect when it is the fixture lying. An absent
// default instead models the host a first Egress actually meets, so an install
// test sees the install and an idempotency test has to STATE that the rule is
// present before it can test the check.
type Runner struct {
	mu   sync.Mutex
	seen []Cmd
	// Respond, when set, decides the result of one command. Returning
	// ErrNoOpinion falls back to the default: success with empty output, except
	// for the presence probes below.
	Respond func(c Cmd, n int) (stdout []byte, err error)
	// OnRun, when set, is called before Respond so a test can count polls.
	OnRun func(c Cmd, n int)
	// LinkLines is consumed one entry per `ip -o link show` invocation, which
	// is how the carrier poll is exercised. The last entry repeats forever.
	LinkLines []string
	// linkShows counts link observations, independent of total command count.
	linkShows int
}

// Run records the command and answers it.
func (r *Runner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	c := Cmd{Name: name, Args: append([]string(nil), args...)}
	r.seen = append(r.seen, c)
	n := len(r.seen) - 1
	linkIdx := 0
	if IsLinkShow(c) {
		linkIdx = r.linkShows
		r.linkShows++
	}
	links := r.LinkLines
	onRun := r.OnRun
	respond := r.Respond
	r.mu.Unlock()

	if onRun != nil {
		onRun(c, n)
	}
	if respond != nil {
		out, err := respond(c, n)
		if !errors.Is(err, ErrNoOpinion) {
			return out, err
		}
	}
	if IsLinkShow(c) && len(links) > 0 {
		idx := linkIdx
		if idx >= len(links) {
			idx = len(links) - 1
		}
		return []byte(links[idx] + "\n"), nil
	}
	// The clean-host default: a presence probe finds nothing (see the type's
	// comment). Everything else is success with empty output.
	if PresenceProbe(c) {
		return nil, ErrAbsent
	}
	return nil, nil
}

// WriteFile records a direct procfs write Egress performs without a command.
// The production path calls os.WriteFile; implementing this optional method on
// the fake Runner lets tests observe and order the write without touching the
// host.
func (r *Runner) WriteFile(path string, data []byte, _ os.FileMode) error {
	r.mu.Lock()
	c := Cmd{Name: "writefile", Args: []string{path, strings.TrimSpace(string(data))}}
	r.seen = append(r.seen, c)
	n := len(r.seen) - 1
	respond := r.Respond
	r.mu.Unlock()
	if respond != nil {
		if _, err := respond(c, n); !errors.Is(err, ErrNoOpinion) {
			return err
		}
	}
	return nil
}

// Calls returns the recorded invocations, copied so a caller may not mutate the
// recorder's history.
func (r *Runner) Calls() []Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Cmd(nil), r.seen...)
}

// Lines returns the recorded invocations as one line each.
func (r *Runner) Lines() []string {
	out := make([]string, 0)
	for _, c := range r.Calls() {
		out = append(out, c.Line())
	}
	return out
}

// IsLinkShow reports whether c is the carrier observation command:
// ip netns exec <ns> ip -o link show dev <tap> (run.sh's carrier check).
func IsLinkShow(c Cmd) bool {
	return c.Name == "ip" && HasPrefixArgs(c.Args, "netns", "exec") &&
		len(c.Args) >= 5 && HasPrefixArgs(c.Args[3:], "ip", "-o", "link", "show")
}

// PresenceProbe reports whether c is an iptables `-C` on either of the two
// chains Egress checks before inserting into: nat POSTROUTING (the masquerade
// rule) and FORWARD (the two ACCEPTs).
//
// The nat form puts `-t nat` BETWEEN `-w` and `-C`
// (`iptables -w -t nat -C POSTROUTING ...`), so the probe scans the argv rather
// than matching a fixed prefix: a prefix check for "-w -C POSTROUTING" matches
// nothing and leaves the nat check answering "present" by default, which is
// exactly the vacuous behaviour this default exists to remove.
func PresenceProbe(c Cmd) bool {
	if c.Name != "iptables" {
		return false
	}
	verb := ""
	for i, a := range c.Args {
		switch a {
		case "-C":
			verb = "-C"
		case "POSTROUTING", "FORWARD":
			if verb == "-C" && i+1 < len(c.Args) {
				return true
			}
		}
	}
	return false
}

// HasPrefixArgs reports whether args begins with prefix.
func HasPrefixArgs(args []string, prefix ...string) bool {
	if len(args) < len(prefix) {
		return false
	}
	for i := range prefix {
		if args[i] != prefix[i] {
			return false
		}
	}
	return true
}

// FindIndex returns the index of the first recorded line containing every one of
// want, or -1.
func FindIndex(lines []string, want ...string) int {
	for i, l := range lines {
		all := true
		for _, w := range want {
			if !strings.Contains(l, w) {
				all = false
				break
			}
		}
		if all {
			return i
		}
	}
	return -1
}

// ListSays answers every `nft -a list chain ip aiboxd postrouting` with one rule
// line — the rule line WITHOUT its indentation and trailing newline — and makes a
// handle delete succeed so the teardown converges after it.
//
// It is for the cases whose point is the SHAPE of one listed line (a comment
// carrying a `#`, content trailing a handle), where a modelled chain would only
// restate the line the test already spells.
func ListSays(rec *Runner, rule string) {
	inner := rec.Respond
	// present models the chain: once the handle-naming delete is accepted the
	// rule is gone, so the teardown's next listing finds nothing and converges
	// instead of spending its bound on a rule the fixture keeps printing.
	present := true
	rec.Respond = func(c Cmd, n int) ([]byte, error) {
		if c.Name == "nft" {
			joined := strings.Join(c.Args, " ")
			if strings.HasPrefix(joined, "-a list chain ip aiboxd postrouting") {
				if !present {
					return []byte("table ip aiboxd {\n\tchain postrouting {\n\t}\n}\n"), nil
				}
				return []byte("table ip aiboxd {\n\tchain postrouting {\n\t\t" + rule + "\n\t}\n}\n"), nil
			}
			if strings.HasPrefix(joined, "delete rule ip aiboxd postrouting handle ") {
				present = false
				return nil, nil
			}
		}
		if inner != nil {
			return inner(c, n)
		}
		return nil, ErrNoOpinion
	}
}

// LinkShowLine is the exact shape `ip -o link show dev tap0` prints, with the
// flag list as the demo's own parser reads it: everything between '<' and '>'
// (run.sh's TAP flag parser).
func LinkShowLine(mac, flags string) string {
	return "3: tap0: <" + flags + "> mtu 1500 qdisc fq_codel state UNKNOWN mode DEFAULT group default qlen 1000\\    link/ether " + mac + " brd ff:ff:ff:ff:ff:ff"
}

var _ ports.Runner = (*Runner)(nil)
