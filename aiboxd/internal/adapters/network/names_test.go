package network

import (
	"context"
	"strings"
	"testing"
)

// TestLongIDsGetDistinctNamespacesAndTaps is finding 4.
//
// `ip netns` handle names and TAP names both have to fit IFNAMSIZ (15 bytes,
// TapNameMaxLen). The adapter PREFIXES the id ("netns-" / "tap-") and then cut
// the result to 15 bytes, so a long id kept only its first 9 (netns) or 11
// (tap) characters — and two sandboxes whose ids agree for that many characters
// got the SAME namespace and TAP name.
//
// The consequence is not just "ip netns add fails": Attach's cleanup path runs
// `ip netns del` / `ip link del` with those names, so the second sandbox's
// failed attach destroyed the FIRST sandbox's live namespace and TAP.
//
// The mutation this asserts against is the plain truncation: restore
// truncName(id) and the two names below become equal.
func TestLongIDsGetDistinctNamespacesAndTaps(t *testing.T) {
	// A shared 24-byte prefix, longer than either truncated budget, differing
	// only after it. "abcdefghij..." is 24 chars; truncation to 9/11 chars of the
	// prefixed name would keep the same characters for both ids.
	const shared = "sandbox-abcdefghijklmnop"
	first := shared + "-one"
	second := shared + "-two"

	if first == second {
		t.Fatal("fixture ids are identical; the test would prove nothing")
	}

	for _, tc := range []struct {
		name string
		fn   func(string) string
		what string
	}{
		{"namespace", netnsName, "netns"},
		{"tap", tapName, "TAP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := tc.fn(first), tc.fn(second)

			if a == b {
				t.Fatalf("%s names for two distinct ids collide: %q for %q and %q; "+
					"Attach's cleanup would then delete the OTHER sandbox's %s",
					tc.what, a, first, second, tc.what)
			}
			for _, n := range []struct {
				id  string
				val string
			}{{first, a}, {second, b}} {
				if len(n.val) > TapNameMaxLen {
					t.Errorf("%s name %q is %d bytes; IFNAMSIZ allows %d",
						tc.what, n.val, len(n.val), TapNameMaxLen)
				}
				if n.val == "" {
					t.Errorf("%s name for %q is empty", tc.what, n.id)
				}
			}
			// Determinism: the same id must always produce the same name, or
			// Attach and Detach disagree and the namespace leaks.
			for i := 0; i < 5; i++ {
				if got := tc.fn(first); got != a {
					t.Fatalf("%s name for %q is not deterministic: %q then %q", tc.what, first, a, got)
				}
			}
		})
	}

	// And the two families are distinguishable, so an id cannot make a
	// namespace name that equals some other sandbox's TAP name.
	if netnsName(first) == tapName(first) {
		t.Fatalf("netns name == TAP name (%q) for one sandbox", netnsName(first))
	}

	// The full Attach path must carry those distinct names through to the
	// commands, because it is the commands that touch the host.
	rec := &recorder{}
	rec.linkLines = []string{linkCarrier}
	n := newAdapter(t, rec, nil)
	attA, err := n.Attach(context.Background(), first)
	if err != nil {
		t.Fatalf("Attach(%q): %v", first, err)
	}
	attB, err := n.Attach(context.Background(), second)
	if err != nil {
		t.Fatalf("Attach(%q): %v", second, err)
	}
	if attA.NetworkID == attB.NetworkID || attA.TAP == attB.TAP {
		t.Fatalf("two sandboxes got the same attachment: %+v and %+v", attA, attB)
	}
	lines := strings.Join(rec.lines(), "\n")
	if strings.Contains(lines, "ip netns add "+attA.NetworkID+"\nip netns add "+attA.NetworkID) {
		t.Log("repeated namespace creation recorded (not an error on its own)")
	}
	for _, want := range []string{
		"ip netns add " + attA.NetworkID,
		"ip netns add " + attB.NetworkID,
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("Attach did not run %q; commands:\n%s", want, lines)
		}
	}
}

// TestShortIDsKeepTheirReadableNames pins the other side of the change: an id
// that already fits must NOT be hashed. A name a human can match to a sandbox is
// the whole reason the prefix exists, and hashing short ids would make every
// `ip netns list` unreadable for no gain in collision resistance.
func TestShortIDsKeepTheirReadableNames(t *testing.T) {
	if got := netnsName("sb-1"); got != "netns-sb-1" {
		t.Errorf("netnsName(sb-1) = %q, want the readable netns-sb-1", got)
	}
	if got := tapName("sb-1"); got != "tap-sb-1" {
		t.Errorf("tapName(sb-1) = %q, want the readable tap-sb-1", got)
	}
}

// TestFittedNamesMayContainAnUnderscore pins that the SANDBOX ID alphabet and
// the HOST NAME alphabet are different things.
//
// Narrowing the sandbox id to the jailer's [A-Za-z0-9.-] must not be read as a
// constraint on names this package derives: fitName joins the readable prefix
// and the hash suffix with '_' (network.go fitName), and a TAP/netns name
// containing '_' is legal for the kernel. A future "tidy-up" that removes the
// separator to match the id rule would make two long ids collide again — the
// exact defect fitName exists to prevent.
func TestFittedNamesMayContainAnUnderscore(t *testing.T) {
	long := "sandbox-" + strings.Repeat("a", 60)
	tap := tapName(long)
	if !strings.Contains(tap, "_") {
		t.Fatalf("tapName(%q) = %q, want the '_' separator between the readable part and the hash", long, tap)
	}
	if len(tap) > TapNameMaxLen {
		t.Errorf("tapName = %q is %d bytes; IFNAMSIZ allows %d", tap, len(tap), TapNameMaxLen)
	}
	if tap != tapName(long) {
		t.Error("tapName is not deterministic for the same id")
	}
	// The hash suffix is derived from the FULL id, so it must not be made out of
	// the truncated prefix: an id differing only past TapNameMaxLen still has to
	// get a different name.
	other := long + "Z"
	if tapName(other) == tap {
		t.Errorf("tapName(%q) == tapName(%q) = %q; two ids differing after truncation share a TAP", long, other, tap)
	}
}
