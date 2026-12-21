package tests

import (
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"reflect"
	"strings"
	"testing"
	"unsafe"
)

// TestDetachFallbackNetnsNameForLongTAP pins the fallback namespace name when
// the attachment has a TAP but no NetworkID and the TAP came from a long
// sandbox id.
//
// FitName truncates such a TAP to `tap-<char>_<9-char hash>` and truncates the
// matching namespace to `netns-<same hash>`. Hashing the already-truncated TAP
// a second time produces a different namespace name, so Detach would delete a
// namespace that does not exist.
func TestDetachFallbackNetnsNameForLongTAP(t *testing.T) {
	const sandboxID = "sandbox-with-a-very-long-identifier-0123456789"
	tap := naming.TapName(sandboxID)
	wantNS := naming.NetnsName(sandboxID)
	if len(tap) != naming.TapNameMaxLen || !strings.HasPrefix(tap, "tap-") || tap[5] != '_' {
		t.Fatalf("fixture: TapName(%q) = %q, want the hashed 15-byte `tap-x_<hash>` form", sandboxID, tap)
	}

	att := egressAttachOK(t)
	v := reflect.ValueOf(&att).Elem()
	for name, value := range map[string]string{"networkID": "", "tap": tap} {
		f := v.FieldByName(name)
		reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().SetString(value)
	}

	rec := &testkit.Runner{}
	if err := newAdapter(t, rec, nil).Detach(ctx(), att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	lines := rec.Lines()
	if findIndex(lines, "ip netns del "+wantNS) < 0 {
		t.Errorf("Detach fallback namespace for TAP %q did not resolve to %q; emitted:\n  %s",
			tap, wantNS, strings.Join(lines, "\n  "))
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "ip netns del ") && line != "ip netns del "+wantNS {
			t.Errorf("Detach deleted namespace %q, want only %q (the double-hashed name is wrong):\n  %s",
				strings.TrimPrefix(line, "ip netns del "), wantNS, strings.Join(lines, "\n  "))
		}
	}
}
