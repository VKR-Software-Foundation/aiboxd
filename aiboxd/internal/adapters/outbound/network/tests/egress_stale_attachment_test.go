package tests

import (
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"errors"
	"strings"
	"testing"
)

// An attachment whose guest address is not the one its network id derives is
// refused before the host is touched.

// TestEgressRefusesAnAttachmentFromAnotherSandbox pins the guard against a
// stale or foreign attachment.
//
// Egress derives every address from att.NetworkID(). An attachment carrying a
// guest address from a different sandbox, or from before per-sandbox subnets,
// would be wired to a segment this id does not serve: the host would route the
// recorded guest address to a veth that has a different /30 behind it, and the
// sandbox would lose every reply with no counter to show it.
//
// Mutation that reddens this: dropping the `att.IP() != subnet.GuestIP` check
// and overwriting the address silently, so a caller's mistake becomes
// mysterious packet loss.
func TestEgressRefusesAnAttachmentFromAnotherSandbox(t *testing.T) {
	rec := &testkit.Runner{}
	att := egressAttachOK(t)
	other, err := att.WithGuestAddress("10.64.0.2", 30)
	if err != nil {
		t.Fatalf("WithGuestAddress: %v", err)
	}
	testkit.UplinkTo(rec)
	before := len(rec.Lines())

	_, err = egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), other)
	if err == nil {
		t.Fatal("Egress wired an attachment whose guest address is not the one its network id " +
			"derives; the host would then route that address to a veth serving another /30")
	}
	if !errors.Is(err, ports.ErrEgress) {
		t.Errorf("refusal = %v, want it to unwrap to ErrEgress", err)
	}
	if !strings.Contains(err.Error(), "10.64.0.2") {
		t.Errorf("refusal %q does not name the guest address it rejected", err)
	}
	if got := rec.Lines()[before:]; len(got) > 1 {
		t.Errorf("Egress touched the host beyond reading the uplink before refusing the "+
			"attachment:\n  %s", strings.Join(got, "\n  "))
	}
}
