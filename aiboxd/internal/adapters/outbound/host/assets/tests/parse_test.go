package tests

import (
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/cli"
)

// SplitArgs must know a verb's own boolean flags before the verb, or `-dry-run
// fetch` consumes `fetch` as the flag's value and finds no verb at all.
func TestSplitArgsRecognisesVerbBoolFlagsBeforeTheVerb(t *testing.T) {
	for _, c := range []struct {
		name   string
		args   []string
		verb   string
		before []string
	}{
		{"dry-run before fetch", []string{"-dry-run", "fetch"}, "fetch", []string{"-dry-run"}},
		{"force before fetch", []string{"-force", "fetch"}, "fetch", []string{"-force"}},
		{"all before clean", []string{"-all", "clean"}, "clean", []string{"-all"}},
		{"dry-run with equals before fetch", []string{"-dry-run=true", "fetch"}, "fetch", []string{"-dry-run=true"}},
		{"dir value is still consumed", []string{"-dir", "/srv/a", "fetch"}, "fetch", []string{"-dir", "/srv/a"}},
		{"unknown non-bool flag consumes its value", []string{"-bogus", "value", "fetch"}, "fetch", []string{"-bogus", "value"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			verb, before, _ := cli.SplitArgs(c.args)
			if verb != c.verb {
				t.Errorf("verb = %q, want %q (before=%v)", verb, c.verb, before)
			}
			if !sameStrings(before, c.before) {
				t.Errorf("before = %v, want %v", before, c.before)
			}
		})
	}
}
