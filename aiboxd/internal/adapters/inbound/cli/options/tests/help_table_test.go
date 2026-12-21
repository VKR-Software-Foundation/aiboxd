package tests

import (
	"bytes"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

func installTestHelpTable() {
	options.SetRootHelpTable(func() (names, descs []string) {
		return []string{"frobnicate"}, []string{"frobnicate the widget"}
	})
}

// TestUsageTextUsesTheInstalledHelpTable: the top-level manual page renders the
// dispatch table the binary installs.
func TestUsageTextUsesTheInstalledHelpTable(t *testing.T) {
	t.Cleanup(func() { options.SetRootHelpTable(nil) })
	installTestHelpTable()

	got := options.UsageText()
	if !strings.Contains(got, "frobnicate the widget") {
		t.Errorf("UsageText() does not render the installed help table:\n%s", got)
	}
}

// TestUsageErrorUsesTheInstalledHelpTable: a usage refusal prints the same page
// the binary's help does.
func TestUsageErrorUsesTheInstalledHelpTable(t *testing.T) {
	t.Cleanup(func() { options.SetRootHelpTable(nil) })
	installTestHelpTable()

	var buf bytes.Buffer
	code := options.UsageError(&buf, "", "")
	if code != options.ExitUsage {
		t.Errorf("UsageError exit code = %d, want %d", code, options.ExitUsage)
	}
	if !strings.Contains(buf.String(), "frobnicate the widget") {
		t.Errorf("UsageError output does not use the installed help table:\n%s", buf.String())
	}
}

// TestUsageTextFallsBackToRootHelpWithoutATable: with no table installed the
// page is RootHelp's.
func TestUsageTextFallsBackToRootHelpWithoutATable(t *testing.T) {
	options.SetRootHelpTable(nil)
	if got, want := options.UsageText(), options.RootHelp(); got != want {
		t.Errorf("UsageText() != RootHelp() with no table installed")
	}
}

// TestRootHelpStaysTableless: RootHelp is the nil-table page for direct callers.
func TestRootHelpStaysTableless(t *testing.T) {
	t.Cleanup(func() { options.SetRootHelpTable(nil) })
	installTestHelpTable()
	if strings.Contains(options.RootHelp(), "frobnicate") {
		t.Errorf("RootHelp() rendered the installed help table; only UsageText() should")
	}
}
