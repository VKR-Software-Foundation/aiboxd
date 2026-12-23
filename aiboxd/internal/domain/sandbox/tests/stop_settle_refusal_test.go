package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// preserveHookArtifacts delegates to the harness's artifact store and runs
// onPreserve before each Preserve, so a test can move the aggregate under the
// stop between the preserve and the settle.
type preserveHookArtifacts struct {
	sandbox.ArtifactStore
	onPreserve func()
}

func (a *preserveHookArtifacts) Preserve(ctx context.Context, sandboxID string) (int64, error) {
	if a.onPreserve != nil {
		a.onPreserve()
	}
	return a.ArtifactStore.Preserve(ctx, sandboxID)
}

// TestStopSettleRefusalSettlesFailed: a preserve that succeeds but whose
// SettleStop is then refused (the aggregate became terminal under the stop)
// must settle the sandbox Failed through SettleFailed, exactly as the snapshot
// capture path does — not return the bare refusal and leave the sandbox
// unsettled.
func TestStopSettleRefusalSettlesFailed(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	d := h.deps()
	d.Artifacts = &preserveHookArtifacts{
		ArtifactStore: h.artifacts,
		onPreserve: func() {
			if err := sb.Advance(sandbox.StateFailed); err != nil {
				t.Errorf("setup: advance sandbox to Failed during preserve: %v", err)
			}
		},
	}

	err := sandbox.NewStopSandbox(d, repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if err == nil {
		t.Fatal("StopSandbox = nil, want the settle refusal")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed: a refused SettleStop must settle Failed", sb.State())
	}
	if !errors.Is(err, sandbox.ErrSandboxFailed) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxFailed: the refusal was not routed through SettleFailed", err)
	}
	if !errors.Is(err, sandbox.ErrInvalidTransition) {
		t.Fatalf("err = %v, want the aggregate's refusal (ErrInvalidTransition) joined", err)
	}
}
