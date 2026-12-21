package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/provision"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"strings"
	"testing"
)

// TestProvisionRefusesMalformedAttachmentBeforeDialOrRPC pins that a bad
// attachment is rejected before the adapter dials the guest or sends any RPC:
// the error must name kata-agent's parser instead of surfacing inside the guest
// after CreateSandbox has already mutated it.
func TestProvisionRefusesMalformedAttachmentBeforeDialOrRPC(t *testing.T) {
	bad := mustAttachment(model.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap0",
		IP:        "10.0.0.2/30",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})

	t.Run("agent.Provision", func(t *testing.T) {
		stub := newTestAgent()
		udsPath, _ := startAgentMuxer(t, stub)
		dialed := false
		a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{
			Dial: func(ctx context.Context, m ports.Machine) (*transport.Client, error) {
				dialed = true
				return transport.NewVsock(ctx, m.VsockPath(), agentTestGuestPort)
			},
		})
		spec := testGuestSpec()
		spec.Network = bad
		m := &testMachine{vsockPath: udsPath, network: bad}

		err := a.Provision(withAgentTimeout(t), m, spec)
		if err == nil {
			t.Fatal("Provision accepted a prefixed guest IP; kata-agent would fail inside the guest")
		}
		if dialed {
			t.Error("Provision dialled the guest before refusing the malformed attachment")
		}
		if !strings.Contains(err.Error(), "IpAddr::from_str") {
			t.Errorf("error %q does not name the agent's parser IpAddr::from_str", err)
		}
		if got := stub.methods(); len(got) != 0 {
			t.Errorf("Provision sent %v before refusing the malformed attachment, want no RPC", got)
		}
	})

	t.Run("provision.Run", func(t *testing.T) {
		dialed := false
		spec := testGuestSpec()
		spec.Network = bad
		err := provision.Run(withAgentTimeout(t), &testMachine{network: bad}, spec, provision.Deps{
			Verb: "provision",
			Ref:  1,
			Dial: func(context.Context, ports.Machine) (*transport.Client, error) {
				dialed = true
				return nil, errors.New("dial must not be called")
			},
		})
		if err == nil {
			t.Fatal("provision.Run accepted a prefixed guest IP")
		}
		if dialed {
			t.Error("provision.Run dialled before refusing the malformed attachment")
		}
		if !strings.Contains(err.Error(), "IpAddr::from_str") {
			t.Errorf("error %q does not name the agent's parser IpAddr::from_str", err)
		}
	})
}
