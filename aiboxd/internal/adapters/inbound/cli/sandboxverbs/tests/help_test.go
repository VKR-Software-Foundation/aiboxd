package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	svhelp "aiboxd/internal/adapters/inbound/cli/sandboxverbs/help"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"aiboxd/internal/domain/sandbox"
)

// --- 2. create forwards what it parsed -------------------------------------

// TestSandboxHelpResolvesNoBackend pins that a help request answers without
// wiring anything. The page is rendered from a table; a help verb that went
// through svinvoke.New would refuse on a host whose resolv.conf names
// only the systemd stub, or with -backend=real's assets missing, for a request
// that asked for none of them.
//
// MUTATION: move the `help` handling below svinvoke.New -> red, because
// the stub resolver below reports the refusal every create verb reports.
func TestSandboxHelpResolvesNoBackend(t *testing.T) {
	prev := svdeps.GroupDeps
	svdeps.GroupDeps = func(*options.Options) (*sandbox.Deps, error) {
		return nil, errors.New("the backend was resolved for a help request")
	}
	t.Cleanup(func() { svdeps.GroupDeps = prev })

	for _, argv := range [][]string{
		{"sandbox-dev", "help"},
		{"sandbox-dev", "help", "exec"},
		{"sandbox-dev", "create", "-h"},
	} {
		code, stdout, stderr := runSandbox(t, argv[1:]...)
		if code != options.ExitOK {
			t.Errorf("`aiboxd %s` exited %d, want %d: %q",
				strings.Join(argv, " "), code, options.ExitOK, stderr)
		}
		if !strings.Contains(stdout, "SYNOPSIS") {
			t.Errorf("`aiboxd %s` printed no page:\n%s", strings.Join(argv, " "), stdout)
		}
	}
}

// TestSandboxVerbHelpReachesTheVerb pins that `sandbox VERB -h` renders that
// verb's page rather than the group's. The root's generic help loop answers
// `<cmd> -h` before the command runs, which is right for a flat command and
// wrong for a group: it can only see `sandbox`, so it would print the group page
// for every verb.
//
// MUTATION: drop `group: true` from the `sandbox` entry in cli.go -> red, because
// `sandbox create -h` then renders the group page, whose SYNOPSIS names no verb.
func TestSandboxVerbHelpReachesTheVerb(t *testing.T) {
	for _, name := range svhelp.VerbOrder {
		if name == "help" {
			continue
		}
		code, stdout, stderr := runSandbox(t, "sandbox-dev", name, "-h")
		if code != options.ExitOK {
			t.Fatalf("`sandbox %s -h` exited %d: %q", name, code, stderr)
		}
		synopsis := testhelp.SectionBody(t, stdout, "SYNOPSIS")
		if !strings.Contains(synopsis, " "+name+" ") {
			t.Errorf("`sandbox %s -h` rendered a page whose SYNOPSIS names no %s verb; "+
				"it is the group page:\n%s", name, name, synopsis)
		}
		if strings.Contains(stdout, "COMMANDS") {
			t.Errorf("`sandbox %s -h` rendered the GROUP page (it has a COMMANDS block)", name)
		}
	}
}

// --- the pages state the real-backend refusal -----------------------------

// TestSandboxPagesStateTheRealBackendRefusal pins the help text to the refusal:
// the group page, the pages of the verbs that refuse, and the root page's
// one-line summary all have to tell a reader BEFORE they type the command that
// -backend=real belongs to the daemon, not to this group.
//
// MUTATION: drop the sentence from sandboxGroupSections -> red on the group page.
// Word a refusing verb's page as if -backend=real worked -> red on that verb. Stop
// naming the daemon verbs -> red, because a refusal without a route forward is
// a trap.
func TestSandboxPagesStateTheRealBackendRefusal(t *testing.T) {
	group := root.GroupUsage()
	desc := testhelp.SectionBody(t, group, "DESCRIPTION")
	for _, part := range []string{"-backend=real", "-backend=fake", "aiboxd create"} {
		if !strings.Contains(desc, part) {
			t.Errorf("the group page's DESCRIPTION does not mention %q:\n%s", part, desc)
		}
	}
	if !strings.Contains(desc, "empty list") {
		t.Errorf("the group page does not say a later invocation starts with an empty list:\n%s", desc)
	}
	for _, verb := range root.VerbNames() {
		page := svhelp.VerbUsage(verb)
		hasRefusal := strings.Contains(page, "-backend=real")
		if want := svdeps.NeedsRealBackend(verb); hasRefusal != want {
			t.Errorf("sandbox %s -h mentions -backend=real = %v, want %v:\n%s",
				verb, hasRefusal, want, page)
		}
	}
	if !strings.Contains(svhelp.Summary(), "-backend=real") {
		t.Errorf("the root page's summary does not warn that -backend=real is refused: %q",
			svhelp.Summary())
	}
}

// --- 6. every page renders through ui ----------------------------------

// TestEverySandboxPageRendersThroughCliui is requirement 6. The layout is
// the ui package's, shared with host/assets and the root page, and the assertion
// is the one ui's own cross-binary test makes: the OPTIONS column is the
// renderer's arithmetic, recomputed INDEPENDENTLY here (2 + the widest label +
// 2) so a change that moves both sides cannot pass.
//
// MUTATION: render a page with a hand-rolled column -> the recomputed column and
// the rendered one disagree. Drop a options.Section -> red on the options.Section list.
func TestEverySandboxPageRendersThroughCliui(t *testing.T) {
	groupOrder := []string{"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS",
		"GLOBAL OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO"}
	assertPageShape(t, "sandbox help", root.GroupUsage(), groupOrder)

	verbOrder := []string{"NAME", "SYNOPSIS", "DESCRIPTION", "OPTIONS",
		"EXIT STATUS", "EXAMPLES", "SEE ALSO"}
	for _, name := range root.VerbNames() {
		assertPageShape(t, "sandbox "+name+" -h", svhelp.VerbUsage(name), verbOrder)
	}
}

// TestSandboxExecDocumentsTheExitCodeResolution is the EXIT STATUS decision,
// written down where a user reads it.
//
// THE TABLE IS READ, NOT THE PROSE. The old assertion was satisfied by the very
// contradiction it was named after: it wanted the words "guest" and "could not
// run" anywhere in the body, so a block claiming code 1 for both meanings passed
// it. This version parses the block into (code, meaning) rows and holds it to what
// svverbs.RunExec returns.
//
// The resolution asserted is the one the code implements: the guest's status is
// 0-255 and is passed through unchanged, so the CLI side has NO spare number. A
// CLI-side failure exits 1 and is told apart from a guest that exited 1 by the
// FAILED: line on stderr. The page must say all of that and must not promise a
// numbers-only distinction the binary cannot make.
//
// MUTATION: claim a code the guest cannot return (say "3 a CLI-side failure") ->
// red, because svverbs.RunExec returns options.ExitFail, not 3. Say the guest's code is
// remapped or bounded below 255 -> red, because the guest row then denies the
// passthrough. Drop the FAILED: sentence -> red, because the collision at 1 is
// then unresolved.
func TestSandboxExecDocumentsTheExitCodeResolution(t *testing.T) {
	page := svhelp.VerbUsage("exec")
	body := testhelp.SectionBody(t, page, "EXIT STATUS")

	// The block is a TABLE or it is not a specification: every row must open with
	// a code (a number or a range written N-M), so a prose paragraph cannot pass
	// by containing the right words.
	type row struct {
		codes   []int
		meaning string
	}
	var rows []row
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		code, meaning, ok := splitExitRow(line)
		if !ok {
			t.Fatalf("exec -h's EXIT STATUS has a line that does not name a code: %q\n%s", line, body)
		}
		rows = append(rows, row{codes: code, meaning: meaning})
	}

	var guestPassThrough bool
	for _, r := range rows {
		if !strings.Contains(r.meaning, "guest") {
			continue
		}
		// Every range that is the guest's must be the guest's WHOLE range: 0-255,
		// because svverbs.RunExec returns int(res.ExitCode) unchanged.
		lo, hi := r.codes[0], r.codes[len(r.codes)-1]
		if lo != 0 || hi != 255 {
			t.Fatalf("exec -h's guest row covers %d-%d, but svverbs.RunExec passes the guest's "+
				"whole 0-255 through:\n%s", lo, hi, body)
		}
		if !strings.Contains(r.meaning, "unchanged") && !strings.Contains(r.meaning, "passed through") {
			t.Fatalf("exec -h's guest row does not say the code is passed through unchanged:\n%s", body)
		}
		guestPassThrough = true
	}
	if !guestPassThrough {
		t.Fatalf("exec -h's EXIT STATUS does not say which codes are the guest's:\n%s", body)
	}

	// The CLI side exits options.ExitFail, and options.ExitFail must be a code inside the guest's
	// range: that is the whole difficulty. Claiming a code OUTSIDE 0-255 would be a
	// claim the binary does not honour.
	found := false
	for _, r := range rows {
		if !strings.Contains(r.meaning, "CLI-side") && !strings.Contains(r.meaning, "never ran") {
			continue
		}
		for _, c := range r.codes {
			if c != options.ExitFail {
				t.Fatalf("exec -h claims code %d for a CLI-side failure, but svverbs.RunExec returns "+
					"options.ExitFail (%d):\n%s", c, options.ExitFail, body)
			}
		}
		found = true
	}
	if !found {
		t.Fatalf("exec -h's EXIT STATUS does not say which code a CLI-side failure exits with:\n%s",
			body)
	}

	// The distinction the binary actually makes is the FAILED: line, so the page
	// has to name it: without that sentence the collision at 1 is unresolved and
	// the reader is left to guess.
	if !strings.Contains(body, "FAILED:") {
		t.Errorf("exec -h does not say how a CLI-side failure is told apart from a guest that "+
			"exited 1; the only signal is the FAILED: line on stderr:\n%s", body)
	}
	// And it must not claim the collision is avoided by the number.
	if strings.Contains(body, "never collides") || strings.Contains(body, "no overlap") {
		t.Errorf("exec -h claims the two failures do not collide, but options.ExitFail is inside the "+
			"guest's 0-255 range:\n%s", body)
	}
}

// --- -h and its siblings ---------------------------------------------------

// TestSandboxHelpDoesNotOutrunAMalformedFlag is H2's second half: help wins, but
// a SIBLING flag that is malformed is still rejected. Answering the page before
// the parse turned `sandbox stop -h -dns=not-an-ip` into a successful invocation
// of a command line that does not parse, which teaches an operator that a typo is
// fine as long as -h is also there.
//
// The malformed value is written `-dns=not-an-ip`, with the value attached: the
// space-separated form is a different case, and it is the one that must WORK
// (`stop -h -dns 192.0.2.53` is a valid page request).
//
// MUTATION: return the page as soon as any -h is seen, before the flag set is
// parsed -> red here, because the bad value is accepted. Remove -dns from
// options.Validate -> red on the verb-page case, which is the one whose value the
// chain has to police itself.
func TestSandboxHelpDoesNotOutrunAMalformedFlag(t *testing.T) {
	cases := map[string][]string{
		"verb page":  {"sandbox-dev", "stop", "-h", "-dns=not-an-ip"},
		"group page": {"sandbox-dev", "-h", "-backend=nope"},
		"help verb":  {"sandbox-dev", "help", "-backend=nope"},
	}
	for name, argv := range cases {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runSandbox(t, argv...)
			if code == options.ExitOK {
				t.Fatalf("`aiboxd %s` exited 0; a malformed sibling flag was accepted alongside "+
					"-h: %q", strings.Join(argv, " "), stderr)
			}
		})
	}
}

// TestSandboxGroupAnswersItsOwnHelp is H2's first half: `aiboxd sandbox-dev -h` must
// be answered by the GROUP, not by the root's `-h <command>` shortcut. The root
// shortcut saw `-h sandbox` and printed the group's page for it, so the group
// never ran and nothing it validates could fire.
//
// The assertion is the group's OWN contract after the page: the same flag set
// that renders the page also has to reject an unparsable value written beside
// -h, and the root shortcut cannot.
//
// MUTATION: let the root's `-h <cmd>` branch take a GROUP command -> red, since
// -backend=nope is then never validated.
func TestSandboxGroupAnswersItsOwnHelp(t *testing.T) {
	code, _, stderr := runSandbox(t, "sandbox-dev", "-h", "-backend=nope")
	if code == options.ExitOK {
		t.Fatalf("`aiboxd sandbox-dev -h -backend=nope` exited 0; the group page was printed without "+
			"the group's flags ever being parsed: %q", stderr)
	}
	if strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("the refusal printed a usage page for a bad -backend, want the refusal only: %q",
			stderr)
	}
}

// TestSandboxGroupPageNamesSandboxDevInSeeAlso pins the cross-references to
// the binary's real command names: the in-process group's pages and manual
// references are `sandbox-dev`, not the daemon `sandbox`, and the group page
// carries the `[fake, in-process]` tag the root page uses.
//
// MUTATION: restore aiboxd-sandbox-create(8) or aiboxd-sandbox(8) -> red.
func TestSandboxGroupPageNamesSandboxDevInSeeAlso(t *testing.T) {
	group := root.GroupUsage()
	desc := testhelp.SectionBody(t, group, "DESCRIPTION")
	if !strings.Contains(desc, "[fake, in-process]") {
		t.Errorf("sandbox-dev group DESCRIPTION does not carry [fake, in-process]:\n%s", desc)
	}
	seeAlso := testhelp.SectionBody(t, group, "SEE ALSO")
	for _, want := range []string{"aiboxd-sandbox-dev-create(8)", "aiboxd-sandbox-dev-exec(8)"} {
		if !strings.Contains(seeAlso, want) {
			t.Errorf("sandbox-dev group SEE ALSO missing %q:\n%s", want, seeAlso)
		}
	}
	for _, bad := range []string{"aiboxd-sandbox-create(8)", "aiboxd-sandbox-exec(8)"} {
		if strings.Contains(seeAlso, bad) {
			t.Errorf("sandbox-dev group SEE ALSO still names %q:\n%s", bad, seeAlso)
		}
	}
	for _, verb := range root.VerbNames() {
		page := svhelp.VerbUsage(verb)
		sa := testhelp.SectionBody(t, page, "SEE ALSO")
		if !strings.Contains(sa, "aiboxd-sandbox-dev(8)") {
			t.Errorf("sandbox-dev %s -h SEE ALSO missing aiboxd-sandbox-dev(8):\n%s", verb, sa)
		}
		if strings.Contains(sa, "aiboxd-sandbox(8)") {
			t.Errorf("sandbox-dev %s -h SEE ALSO names the daemon group aiboxd-sandbox(8):\n%s", verb, sa)
		}
	}
}

// --- the pages state facts the code implements ----------------------------

// TestSandboxGroupPageMarksNoFlagRequired is H3: the group binds no socket and
// runs no asset preflight, so it has no required flag — and the marker is a
// claim about the mode the page describes. `sandbox list -dns 192.0.2.53` exits
// 0 with none of -auth-token, -chroot-base or -cache-dir set, so a page calling
// them required is false on every verb.
//
// The ROOT and `run` pages keep the marker, and that half is asserted here too so
// a fix that dropped it everywhere would red.
//
// MUTATION: pass requiredFlagNames to the group page or to svhelp.VerbUsage ->
// red on the first loop. Pass nil to the root page -> red on the second.
func TestSandboxGroupPageMarksNoFlagRequired(t *testing.T) {
	pages := map[string]string{"group": root.GroupUsage()}
	for _, name := range root.VerbNames() {
		pages[name+" -h"] = svhelp.VerbUsage(name)
	}
	for what, page := range pages {
		header := "OPTIONS"
		if what == "group" {
			header = "GLOBAL OPTIONS"
		}
		body := testhelp.SectionBody(t, page, header)
		if strings.Contains(body, "(required)") {
			t.Errorf("%s marks a flag required; nothing the sandbox group does binds a socket or "+
				"preflights an asset, so no flag on it is required:\n%s", what, body)
		}
	}

	for what, page := range map[string]string{"root": testhelp.RootHelp(t), "run -h": options.RunUsage()} {
		// Both pages put the daemon's settings — the ones a real backend preflights
		// and the token the API needs — in RUN OPTIONS. GLOBAL OPTIONS holds only
		// the ROOT's own flags (-config), none of which is required; the root page's
		// (required) markers are therefore in RUN OPTIONS, and that is where this
		// checks them.
		if body := testhelp.SectionBody(t, page, "RUN OPTIONS"); !strings.Contains(body, "(required)") {
			t.Errorf("the %s page marks no flag required, but serving needs a token and a real "+
				"backend needs -chroot-base and -cache-dir:\n%s", what, body)
		}
	}
	for what, page := range map[string]string{"root": testhelp.RootHelp(t)} {
		if body := testhelp.SectionBody(t, page, "GLOBAL OPTIONS"); strings.Contains(body, "(required)") {
			t.Errorf("the %s page's GLOBAL OPTIONS marks a flag required, but it holds only "+
				"-config, which every command runs without:\n%s", what, body)
		}
	}
}

// TestSandboxExamplesAreWithinOneProcess is H4: every example that names a
// sandbox has to be an invocation that can WORK, and no invocation can reach a
// sandbox an earlier invocation created. An example set is a set of things a
// reader will type, so an example teaching create-then-exec cannot be shipped
// beside a DESCRIPTION saying the sandbox lives only in the process that made
// it.
//
// The policy, stated once and asserted here: a `sandbox exec|get|stop <name>`
// example is only lawful on that verb's own page, where a `create` in the SAME
// invocation block precedes it. Group and verb pages list single invocations.
//
// MUTATION: put `aiboxd sandbox-dev exec sb-1 -- ...` in the group's EXAMPLES, or
// keep it on exec's page with no create before it -> red.
func TestSandboxExamplesAreWithinOneProcess(t *testing.T) {
	for _, line := range strings.Split(testhelp.SectionBody(t, root.GroupUsage(), "EXAMPLES"), "\n") {
		if verb, operand, ok := sandboxInvocationIn(line); ok && operand != "" {
			t.Errorf("the group page's EXAMPLES runs `sandbox %s %s`, which cannot reach a "+
				"sandbox another invocation created: %q", verb, operand, line)
		}
	}
	for _, line := range strings.Split(testhelp.SectionBody(t, svhelp.VerbUsage("exec"), "EXAMPLES"), "\n") {
		verb, operand, ok := sandboxInvocationIn(line)
		if !ok || operand == "" || verb != "exec" {
			continue
		}
		// The policy is "a create in the SAME invocation block precedes it", so the
		// example block has to CONTAIN that create. A block that merely documents a
		// NAME the reader cannot obtain is the defect; a block that shows how to
		// obtain it is the fix.
		if !execExamplesCreateTheirOperand(testhelp.SectionBody(t, svhelp.VerbUsage("exec"), "EXAMPLES")) {
			t.Errorf("exec -h's EXAMPLES invokes `sandbox exec %s` in its own process, where no "+
				"such sandbox can exist, and the block shows no `sandbox create` that would make "+
				"one: %q", operand, line)
		}
	}
}
