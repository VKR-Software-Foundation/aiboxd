// Package cliui renders a command-line tool's manual pages.
//
// It exists because two binaries print help and both must print the SAME shape:
// `aiboxd` and `assets`. Rendering a flag set through Go's `flag` package
// PrintDefaults produces what an operator sees as output, not as a manual page —
// a tab-wrapped paragraph under each flag, prose where a phrase belongs, defaults
// inline so long paths wrap onto a third line, and no EXIT STATUS or EXAMPLES at
// all. That was rejected once, on `aiboxd`; `assets` still did it. The fix is
// one renderer with two consumers, not a second renderer that can drift.
//
// THE SINGLE SOURCE OF TRUTH FOR A FLAG IS ITS `flag` REGISTRATION. Its name, its
// value type (which decides the metavariable), its default (flag.DefValue) and its
// terse Usage all live there, and this package only lays them out. A second
// (name, placeholder, phrase) table beside the registration is the drift this
// design avoids: one of the two copies always outlives the flag it describes.
// Requiredness is the one fact registration cannot carry, so it is a parameter
// the caller supplies from its own preflight rather than a list this package
// keeps.
//
// Nothing here knows what a sandbox or an asset is: the binary name, the
// description, the examples and the required set are all arguments.
package cliui

import (
	"flag"
	"fmt"
	"strings"
)

// WrapColumn is where a rendered line wraps. A row longer than this has been
// left unwrapped by mistake, which is what the consumers' tests catch.
const WrapColumn = 100

// Section is one titled block of a manual page. The header is printed as given,
// at the margin; a man page's headers are capitals, which the caller supplies
// because it also decides the page's section list.
type Section struct {
	// Header is the section's title, e.g. "OPTIONS".
	Header string
	// Lines is the block's body, one rendered line per element.
	Lines []string
}

// ManualPage renders sections as a man page's body: each header in capitals at
// the margin, one blank line between blocks, and one trailing newline.
func ManualPage(sections ...Section) string {
	var blocks []string
	for _, s := range sections {
		blocks = append(blocks, s.Header+"\n"+strings.Join(s.Lines, "\n"))
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

// Columns lays label/description rows out with every description at ONE column,
// computed across the whole block. The column is intrinsic (the widest label plus
// a two-space gutter), never a tab: a tab is one byte and eight columns on screen,
// which is exactly how PrintDefaults misaligns.
func Columns(labels, descs []string) []string {
	out := make([]string, 0, len(labels))
	col := ColumnWidth(labels)
	for i, label := range labels {
		pad := col - len(label)
		if pad < 1 {
			pad = 1
		}
		out = append(out, "  "+label+strings.Repeat(" ", pad)+descs[i])
	}
	return out
}

// ColumnWidth is the width of a block's label column: the widest label and the
// two-space gutter after it. It is exported to the consumers' view as
// OptionColumn, because "every row of a block starts its description at the same
// column" is a claim a test has to be able to measure.
func ColumnWidth(labels []string) int {
	col := 0
	for _, l := range labels {
		if len(l)+2 > col {
			col = len(l) + 2
		}
	}
	return col
}

// WrapParagraph breaks text into lines at most WrapColumn wide, indenting every
// line by two spaces. It is used for prose sections, where a long line is the one
// defect this fixes.
func WrapParagraph(text string) []string {
	var lines []string
	cur := "  "
	for _, word := range strings.Fields(text) {
		if len(cur)+1+len(word) > WrapColumn {
			lines = append(lines, cur)
			cur = "  " + word
			continue
		}
		if cur == "  " {
			cur += word
			continue
		}
		cur += " " + word
	}
	return append(lines, cur)
}

// ArgPlaceholder is the metavariable a flag takes, derived from its registered
// type. A bool takes none: `-quiet`, not `-quiet <bool>`.
func ArgPlaceholder(f *flag.Flag) string {
	switch fmt.Sprintf("%T", f.Value) {
	case "*flag.boolValue":
		return ""
	case "*flag.intValue", "*flag.uintValue", "*flag.int64Value", "*flag.uint64Value":
		return "<n>"
	case "*flag.stringValue":
		return "<string>"
	}
	return "<value>"
}

// OptionEntry is one flag's row in an OPTIONS block: its label and description on
// the entry line, and its default on a separate line when it has one.
type OptionEntry struct {
	Label string
	Desc  string
	// Def is the flag's default, rendered on its own aligned line. It is empty
	// when the flag has none (or has the zero value), and is never put on the
	// entry line: a resolved asset path is longer than the wrap column.
	Def string
	// Required marks a flag the binary refuses to start without in the mode the
	// page is describing.
	Required bool
}

// OptionEntries is a flag set as OPTIONS entries, in declaration order.
//
// requiredOf decides the marker per flag NAME, so the caller that knows the mode
// (real backend, API served) supplies the set rather than this package guessing.
func OptionEntries(fs *flag.FlagSet, requiredOf func(string) bool) []OptionEntry {
	var entries []OptionEntry
	fs.VisitAll(func(f *flag.Flag) {
		label := "-" + f.Name
		if placeholder := ArgPlaceholder(f); placeholder != "" {
			label += " " + placeholder
		}
		e := OptionEntry{Label: label, Desc: f.Usage, Required: requiredOf != nil && requiredOf(f.Name)}
		if f.DefValue != "" && f.DefValue != "false" {
			e.Def = f.DefValue
		}
		entries = append(entries, e)
	})
	return entries
}

// OptionColumn is where an OPTIONS block's description column starts, given the
// entries it will render. A test that asserts "the second *binary* lays a block
// out the same way" needs a value produced by the renderer rather than a copy of
// its formula, so the column is computed here, once, for both consumers.
func OptionColumn(entries []OptionEntry) int {
	labels := make([]string, len(entries))
	for i, e := range entries {
		labels[i] = e.Label
	}
	return ColumnWidth(labels)
}

// RenderOptions lays entries out as one OPTIONS block: every entry line shares the
// description column, "(required)" leads the description where it applies, and
// every default follows on a line of its own aligned to the same column.
func RenderOptions(entries []OptionEntry) []string {
	labels := make([]string, len(entries))
	descs := make([]string, len(entries))
	for i, e := range entries {
		labels[i] = e.Label
		descs[i] = e.Desc
		if e.Required {
			descs[i] = "(required) " + descs[i]
		}
	}
	col := ColumnWidth(labels)

	lines := Columns(labels, descs)
	// Defaults ride their own line. They are emitted in the entries' order and
	// indented to the same description column, so a long path reads as a
	// continuation of its flag rather than as a wrapped sentence.
	byLabel := map[string]string{}
	for _, e := range entries {
		if e.Def != "" {
			byLabel[e.Label] = e.Def
		}
	}
	out := make([]string, 0, len(lines)+len(byLabel))
	for i, line := range lines {
		out = append(out, line)
		if def, ok := byLabel[entries[i].Label]; ok {
			out = append(out, "  "+strings.Repeat(" ", col)+"default: "+def)
		}
	}
	return out
}

// OptionsSection is the whole OPTIONS block as a Section: the common case, so a
// page cannot forget to render the flags it parsed.
//
// A command that registers no flags says so rather than printing a bare header
// over an empty block: an empty OPTIONS heading reads as a renderer bug, and
// "this command takes no options" is the fact a reader wants.
func OptionsSection(header string, entries []OptionEntry) Section {
	if len(entries) == 0 {
		return Section{Header: header, Lines: WrapParagraph("This command takes no options.")}
	}
	return Section{Header: header, Lines: RenderOptions(entries)}
}

// CommandPage is `<cmd> -h`: the command's own page. It carries the flags THAT
// command parses and no other, so a command's page is not its parent's manual
// wearing a command's name.
//
// binary and pathPrefix build the page's own words: SYNOPSIS is
// "<pathPrefix>[GLOBAL OPTIONS] <cmd> [OPTIONS]", and NAME is
// "<pathPrefix><cmd> - <description>". assets and aiboxd differ only there.
//
// The OPTIONS block's header is the caller's, because the two binaries name it
// differently on purpose: aiboxd's command pages say RUN OPTIONS, so a reader
// can tell the command's flags from the root's GLOBAL OPTIONS on the page above.
//
// extra sections are the command's own subject matter (CHECKS), and sit after
// the OPTIONS block; tail sections are reference prose (REAL BACKEND, DNS), and
// sit after them, before EXIT STATUS.
//
// examples and seeAlso are the caller's: what a real invocation of this command
// looks like is the one thing a shared renderer cannot know.
func CommandPage(binary, pathPrefix, cmd, description string, fs *flag.FlagSet,
	requiredOf func(string) bool, optionsHeader string, extra, tail []Section,
	examples, seeAlso []string) string {
	return CommandPageWithExitStatus(binary, pathPrefix, cmd, description, fs, requiredOf,
		optionsHeader, extra, tail, ExitStatusLines(), examples, seeAlso, "")
}

// CommandPageWithExitStatus is CommandPage with the caller's EXIT STATUS block
// rather than the family's three codes.
//
// It exists for a command whose process status IS the payload, which the family's
// 0/1/2 cannot describe: `sandbox exec` exits with the guest's own code, and a
// page that printed "1 the command failed" beside it would be quoting a rule the
// verb does not follow.
//
// SYNOPSIS is "... <cmd> [OPTIONS]" plus the operand when there is one: a verb
// whose page said `stop [OPTIONS]` and nothing else told the reader nothing
// about the NAME it takes, which is the argument the SYNOPSIS line exists for.
// The operand is the caller's, like every other word the renderer cannot know.
func CommandPageWithExitStatus(binary, pathPrefix, cmd, description string, fs *flag.FlagSet,
	requiredOf func(string) bool, optionsHeader string, extra, tail []Section,
	exitStatus, examples, seeAlso []string, operand string) string {
	synopsis := "  " + pathPrefix + "[GLOBAL OPTIONS] " + cmd + " [OPTIONS]"
	if operand != "" {
		synopsis += " " + operand
	}
	sections := []Section{
		{Header: "NAME", Lines: []string{"  " + pathPrefix + cmd + " - " + description}},
		{Header: "SYNOPSIS", Lines: []string{synopsis}},
		{Header: "DESCRIPTION", Lines: WrapParagraph(description)},
		OptionsSection(optionsHeader, OptionEntries(fs, requiredOf)),
	}
	sections = append(sections, extra...)
	// Reference sections (REAL BACKEND, DNS) follow the OPTIONS block and the
	// command's own material, and precede EXIT STATUS: a man page's reference
	// prose belongs with the specification, not after the examples that
	// illustrate it.
	sections = append(sections, tail...)
	sections = append(sections,
		Section{Header: "EXIT STATUS", Lines: exitStatus},
		Section{Header: "EXAMPLES", Lines: examples},
		Section{Header: "SEE ALSO", Lines: seeAlso},
	)
	_ = binary
	return ManualPage(sections...)
}

// ExitStatusLines is the EXIT STATUS block every page of this tool family
// prints. The three codes are the family's discipline (cmd/assets/main.go's
// package comment and cmd/aiboxd's exitOK/exitFail/exitUsage): 0 success, 1 the
// command ran and failed, 2 the command line was wrong. They are shared because a
// caller cannot tell the two binaries apart from their exit codes, which is the
// point of sharing them.
func ExitStatusLines() []string {
	return []string{
		"  0  success",
		"  1  the command failed",
		"  2  the command line was wrong",
	}
}
