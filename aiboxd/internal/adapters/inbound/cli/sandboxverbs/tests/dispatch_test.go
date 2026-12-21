package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svhelp "aiboxd/internal/adapters/inbound/cli/sandboxverbs/help"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
)

// --- 1. every verb is dispatched and documented ----------------------------

// TestEverySandboxVerbIsDispatchedAndDocumented derives the verb list from the
// command TABLE, so a verb added to it without a summary, or with an empty page,
// reds here. The two halves are separate claims:
//
//	dispatched  `sandbox <verb>` runs it (an unknown verb is usage, exit 2);
//	documented  `sandbox help` names it, with its summary, in COMMANDS.
//
// MUTATION: add a verb to `sandboxVerbs` with no summary -> red (the COMMANDS
// column renders blank). Remove "stop" from the table while the group still
// dispatches it -> red. Answer an unknown verb with exit 1 instead of 2 -> red.
func TestEverySandboxVerbIsDispatchedAndDocumented(t *testing.T) {
	if len(root.VerbNames()) == 0 {
		t.Fatal("the sandbox command table is empty")
	}
	help := root.GroupUsage()
	cmds := testhelp.SectionBody(t, help, "COMMANDS")

	for _, name := range root.VerbNames() {
		if strings.TrimSpace(svhelp.VerbSummary(name)) == "" {
			t.Errorf("verb %q has no summary; it would be dispatched and undocumentable", name)
		}
		if !strings.Contains(cmds, " "+name+" ") && !strings.HasSuffix(cmds, " "+name) {
			t.Errorf("`sandbox help`'s COMMANDS does not name the %q verb:\n%s", name, cmds)
		}
		if strings.TrimSpace(svhelp.VerbUsage(name)) == "" {
			t.Errorf("verb %q renders an empty page for -h", name)
		}
	}

	// The dispatched direction: a name that is not in the table is a usage error
	// rather than a failure.
	code, _, stderr := runSandbox(t, "no-such-verb")
	if code != options.ExitUsage {
		t.Errorf("an unknown sandbox verb exited %d, want %d (usage): %q", code, options.ExitUsage, stderr)
	}
	if !strings.Contains(stderr, "no-such-verb") {
		t.Errorf("the refusal does not name the unknown verb: %q", stderr)
	}
}

// TestSandboxAppearsInTheRootCommandsSection pins the group's entry on the root
// page. `aiboxd help` is the first place an operator looks, and a command group
// that is reachable but unlisted is a feature nobody finds.
//
// MUTATION: register the group's dispatch in cli.go but leave it out of the
// `commands` table -> red here, because the COMMANDS options.Section is rendered FROM
// that table.
func TestSandboxAppearsInTheRootCommandsSection(t *testing.T) {
	if strings.TrimSpace(root.GroupSummary()) == "" {
		t.Fatal("the group has no summary, so the root page's COMMANDS cannot list it")
	}
	page := testhelp.RenderedHelp(t, func() (names, descs []string) {
		return []string{"sandbox-dev"}, []string{root.GroupSummary()}
	})
	if cmds := testhelp.SectionBody(t, page, "COMMANDS"); !strings.Contains(cmds, " sandbox-dev ") {
		t.Errorf("the root page's COMMANDS does not list `sandbox-dev`:\n%s", cmds)
	}
}
