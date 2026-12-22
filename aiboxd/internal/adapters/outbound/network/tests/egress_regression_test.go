package tests

import (
	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Regression tests for the egress firewall leak, uplink recording, cleanup
// context and direct procfs write findings.

func forwardSpecKey(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-s" || args[i] == "-d" {
			return args[i] + " " + args[i+1]
		}
	}
	return ""
}

// TestEgressUnwindsPartialForwardAcceptOnInsertFailure pins that a failure
// halfway through AddForwardAccept still reverses the rule that was inserted.
//
// The first direction's ACCEPT is already in the host's FORWARD chain when the
// second insert fails; because the attachment is never persisted with a host
// peer, nothing later will remove it unless Egress itself unwinds it.
func TestEgressUnwindsPartialForwardAcceptOnInsertFailure(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	subnet := wantedGuestNetwork(t, "sb-1")
	present := map[string]bool{}

	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if isProxyARPReadBack(c) {
			return []byte("1\n"), nil
		}
		if c.Name != "iptables" {
			return nil, errNoOpinion
		}
		switch {
		case hasPrefixArgs(c.Args, "-w", "-C", "FORWARD"):
			if present[forwardSpecKey(c.Args)] {
				return nil, nil
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		case hasPrefixArgs(c.Args, "-w", "-I", "FORWARD", "1"):
			if strings.Contains(strings.Join(c.Args, " "), "-d "+subnet) {
				return nil, errors.New("iptables: Permission denied")
			}
			present[forwardSpecKey(c.Args)] = true
			return nil, nil
		case hasPrefixArgs(c.Args, "-w", "-D", "FORWARD"):
			key := forwardSpecKey(c.Args)
			if present[key] {
				delete(present, key)
				return nil, nil
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		}
		return nil, errNoOpinion
	}

	before := len(rec.Lines())
	_, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err == nil {
		t.Fatal("Egress succeeded although the second FORWARD ACCEPT insert failed")
	}
	if !errors.Is(err, ports.ErrEgress) {
		t.Errorf("Egress error = %v, want ErrEgress", err)
	}
	after := rec.Lines()[before:]
	if findIndex(after, "-D FORWARD", "-s "+subnet) < 0 {
		t.Errorf("failed Egress left the already-inserted FORWARD ACCEPT in place; emitted:\n  %s",
			strings.Join(after, "\n  "))
	}
}

// TestEgressFailedAttachmentWithNoHostPeerStillRemovesRules pins that DetachRule
// no longer skips firewall cleanup merely because HostPeer is empty. A failed
// attachment has HostPeer()=="" even though Egress recorded the sandbox's
// network id and may have installed rules for it.
func TestEgressFailedAttachmentWithNoHostPeerStillRemovesRules(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	nat := iptablesNatTable(rec)
	e := egressSliceAdapter(rec, iptablesBackend)
	att := egressAttachOK(t)
	if att.HostPeer() != "" {
		t.Fatalf("fixture: bare attachment already has HostPeer %q", att.HostPeer())
	}
	if _, err := e.Egress(ctx(), att); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	before := len(rec.Lines())

	var errs []error
	e.DetachRule(ctx(), att, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	after := rec.Lines()[before:]
	subnet := wantedGuestNetwork(t, "sb-1")
	wantNat := "-s " + subnet + " -o " + provenUplink + " -j MASQUERADE"
	if findIndex(after, "-D POSTROUTING", "-o "+provenUplink, subnet) < 0 {
		t.Errorf("DetachRule skipped the MASQUERADE delete for an attachment with no HostPeer:\n  %s",
			strings.Join(after, "\n  "))
	}
	if findIndex(after, "-D FORWARD", "-s "+subnet) < 0 || findIndex(after, "-D FORWARD", "-d "+subnet) < 0 {
		t.Errorf("DetachRule skipped the FORWARD ACCEPT deletes for an attachment with no HostPeer:\n  %s",
			strings.Join(after, "\n  "))
	}
	if got := nat.count(wantNat); got != 0 {
		t.Errorf("%d MASQUERADE rule(s) survived teardown: %v", got, nat.rules)
	}
}

// TestDetachRuleUsesRecordedUplinkAfterHostSwitch pins that teardown names the
// device the rule was inserted on, not whatever the host's default route is at
// teardown time. A host that switches uplink would otherwise leak the old rule.
func TestDetachRuleUsesRecordedUplinkAfterHostSwitch(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	nat := iptablesNatTable(rec)
	e := egressSliceAdapter(rec, iptablesBackend)
	att := egressAttachOK(t)
	got, err := e.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}

	// The host switches its default route between Egress and Detach.
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte("default via 192.168.1.1 dev eth1 proto dhcp metric 600\n"), nil
		}
		return inner(c, n)
	}
	before := len(rec.Lines())
	var errs []error
	e.DetachRule(ctx(), got, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	after := rec.Lines()[before:]
	subnet := wantedGuestNetwork(t, "sb-1")
	if findIndex(after, "-D POSTROUTING", "-o "+provenUplink, subnet) < 0 {
		t.Errorf("DetachRule did not delete the rule naming the original uplink %s:\n  %s",
			provenUplink, strings.Join(after, "\n  "))
	}
	if findIndex(after, "-D POSTROUTING", "-o eth1") >= 0 {
		t.Errorf("DetachRule deleted a rule naming the NEW uplink eth1; the inserted rule was on %s:\n  %s",
			provenUplink, strings.Join(after, "\n  "))
	}
	wantNat := "-s " + subnet + " -o " + provenUplink + " -j MASQUERADE"
	if got := nat.count(wantNat); got != 0 {
		t.Errorf("%d MASQUERADE rule(s) leaked on %s after the host switched uplink: %v",
			got, provenUplink, nat.rules)
	}
}

// TestDetachRuleAfterRestartUsesAttachmentUplink pins that teardown after a
// process restart uses the uplink recorded on the attachment, not the host's
// current default route. A fresh adapter has no in-memory uplink record, so an
// attachment that carries the uplink is the only thing that names the device the
// rule was inserted on.
func TestDetachRuleAfterRestartUsesAttachmentUplink(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	nat := iptablesNatTable(rec)
	att := egressAttachOK(t)
	got, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if got.Uplink() != provenUplink {
		t.Fatalf("Egress attachment Uplink = %q, want %q", got.Uplink(), provenUplink)
	}

	// A fresh adapter has no in-memory record, and the host's default route has
	// switched to eth1 by the time teardown runs.
	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte("default via 192.168.1.1 dev eth1 proto dhcp metric 600\n"), nil
		}
		return inner(c, n)
	}
	before := len(rec.Lines())
	var errs []error
	egressSliceAdapter(rec, iptablesBackend).DetachRule(ctx(), got, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	after := rec.Lines()[before:]
	subnet := wantedGuestNetwork(t, "sb-1")
	if findIndex(after, "-D POSTROUTING", "-o "+provenUplink, subnet) < 0 {
		t.Errorf("DetachRule after restart did not delete the rule naming the attachment's uplink %s:\n  %s",
			provenUplink, strings.Join(after, "\n  "))
	}
	if findIndex(after, "-D POSTROUTING", "-o eth1") >= 0 {
		t.Errorf("DetachRule after restart deleted a rule naming the current default route eth1:\n  %s",
			strings.Join(after, "\n  "))
	}
	wantNat := "-s " + subnet + " -o " + provenUplink + " -j MASQUERADE"
	if got := nat.count(wantNat); got != 0 {
		t.Errorf("%d MASQUERADE rule(s) leaked on %s after restart teardown: %v", got, provenUplink, nat.rules)
	}
}

// TestNftDetachRuleUsesRecordedUplinkAfterHostSwitch is the nft half of the
// uplink-recording regression.
func TestNftDetachRuleUsesRecordedUplinkAfterHostSwitch(t *testing.T) {
	rec := &testkit.Runner{}
	f := &nftFixture{}
	nftBackend(rec, f)
	rec.LinkLines = []string{linkCarrier}
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	e := egressSliceAdapter(rec, nftBackendOnly)
	att := egressAttachOK(t)
	got, err := e.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if len(f.rules) != 1 {
		t.Fatalf("fixture: nft masquerade rules = %v, want 1", nftBodies(f.rules))
	}
	insertedHandle := f.rules[0].handle

	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte("default via 192.168.1.1 dev eth1 proto dhcp metric 600\n"), nil
		}
		return inner(c, n)
	}
	before := len(rec.Lines())
	var errs []error
	e.DetachRule(ctx(), got, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	if len(f.rules) != 0 {
		t.Errorf("nft masquerade rule(s) survived after host switched uplink: %v", nftBodies(f.rules))
	}
	after := rec.Lines()[before:]
	// The handle belongs to the rule naming the RECORDED uplink, so a teardown
	// that chose a handle for a rule naming eth1 would be visible here.
	want := "nft delete rule ip aiboxd postrouting handle " + strconv.Itoa(insertedHandle)
	if findIndex(after, want) < 0 {
		t.Errorf("DetachRule did not delete the nft rule naming original uplink %s (want %q):\n  %s",
			provenUplink, want, strings.Join(after, "\n  "))
	}
	if findIndex(after, "eth1") >= 0 {
		t.Errorf("DetachRule named the new uplink eth1 instead of %s:\n  %s",
			provenUplink, strings.Join(after, "\n  "))
	}
	assertNoBodyMatchDelete(t, after)
}

// TestEgressUnwindUsesBoundedDetachedContext pins that undo commands survive a
// cancelled caller context and run under a bounded timeout.
func TestEgressUnwindUsesBoundedDetachedContext(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	att := egressAttachOK(t)
	callerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rec.OnRun = func(c testkit.Cmd, _ int) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "link", "add") {
			cancel()
		}
	}
	probe := &recordingCtxRunner{Runner: rec}
	_, err := egressSliceAdapter(probe, iptablesBackend).Egress(callerCtx, att)
	if err == nil {
		t.Fatal("Egress returned nil after the caller context was cancelled")
	}
	delLine := "ip link del " + vethHostName(att.NetworkID())
	entry, ok := probe.find(delLine)
	if !ok {
		t.Fatalf("failed Egress did not unwind the veth %s; recorded:\n  %s",
			vethHostName(att.NetworkID()), strings.Join(probe.lines(), "\n  "))
	}
	if entry.cancelled {
		t.Errorf("undo command %q ran with the caller's cancelled context", entry.line)
	}
	if !entry.hasDeadline {
		t.Errorf("undo command %q ran without a bounded cleanup deadline", entry.line)
	}
}

type ctxRecord struct {
	line        string
	cancelled   bool
	hasDeadline bool
}

type recordingCtxRunner struct {
	*testkit.Runner
	mu      sync.Mutex
	records []ctxRecord
}

func (r *recordingCtxRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	_, hasDeadline := ctx.Deadline()
	r.mu.Lock()
	r.records = append(r.records, ctxRecord{
		line:        name + " " + strings.Join(args, " "),
		cancelled:   ctx.Err() != nil,
		hasDeadline: hasDeadline,
	})
	r.mu.Unlock()
	if ctx.Err() != nil {
		return nil, errors.New("context canceled before running " + name)
	}
	return r.Runner.Run(ctx, name, args...)
}

func (r *recordingCtxRunner) find(prefix string) (ctxRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rec := range r.records {
		if strings.HasPrefix(rec.line, prefix) {
			return rec, true
		}
	}
	return ctxRecord{}, false
}

func (r *recordingCtxRunner) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.records))
	for _, rec := range r.records {
		out = append(out, rec.line)
	}
	return out
}

// TestEgressFailureReportsUnwindError pins that an undo failure is reported
// alongside the primary step error rather than silently ignored.
func TestEgressFailureReportsUnwindError(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if isProxyARPReadBack(c) {
			return []byte("1\n"), nil
		}
		if strings.Contains(c.Line(), "-A POSTROUTING") {
			return nil, errors.New("iptables: Permission denied")
		}
		if c.Name == "ip" && hasPrefixArgs(c.Args, "link", "del") {
			return nil, errors.New("ip: Operation not permitted")
		}
		return nil, errNoOpinion
	}
	_, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err == nil {
		t.Fatal("Egress succeeded although the masquerade insert failed")
	}
	if !errors.Is(err, ports.ErrEgress) {
		t.Errorf("Egress error = %v, want ErrEgress", err)
	}
	if !strings.Contains(err.Error(), "Operation not permitted") {
		t.Errorf("Egress error %q swallowed the failed undo's error", err)
	}
}

// TestEgressHostForwardingUsesDirectProcWrite pins that host forwarding is
// written directly to procfs, not through `sh -c "echo 1 > ..."`.
func TestEgressHostForwardingUsesDirectProcWrite(t *testing.T) {
	rec := &testkit.Runner{}
	_, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]
	idx := findIndex(lines, "writefile", egress.ProcSysForward)
	if idx < 0 {
		t.Fatalf("host forwarding was not a direct write to %s; emitted:\n  %s",
			egress.ProcSysForward, strings.Join(lines, "\n  "))
	}
	c := callAt(t, rec, start, idx)
	if c.Name != "writefile" || !hasPrefixArgs(c.Args, egress.ProcSysForward, "1") {
		t.Errorf("forwarding write = %q, want writefile %s 1", c.Line(), egress.ProcSysForward)
	}
	for _, l := range lines {
		if strings.Contains(l, "sh -c") || strings.Contains(l, "echo 1") {
			t.Errorf("host forwarding used a shell redirect: %q", l)
		}
	}
}

// TestEgressFailsWhenHostForwardingWriteFails pins the error path of the direct
// procfs write: it must be a typed ErrEgress naming forwarding and unwind.
func TestEgressFailsWhenHostForwardingWriteFails(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.Name == "writefile" {
			return nil, errors.New("write " + egress.ProcSysForward + ": permission denied")
		}
		return nil, errNoOpinion
	}
	before := len(rec.Lines())
	_, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err == nil {
		t.Fatal("Egress returned nil when writing host forwarding failed")
	}
	if !errors.Is(err, ports.ErrEgress) {
		t.Errorf("Egress error = %v, want ErrEgress", err)
	}
	if !strings.Contains(err.Error(), "forwarding") {
		t.Errorf("Egress error %q does not name the forwarding step", err)
	}
	after := rec.Lines()[before:]
	if findIndex(after, "ip link del "+vethHostName(att.NetworkID())) < 0 {
		t.Errorf("failed Egress left the veth behind:\n  %s", strings.Join(after, "\n  "))
	}
}
