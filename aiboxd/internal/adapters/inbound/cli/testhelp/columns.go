package testhelp

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// SectionHeaders is every help-page section header, in page order. Bounding a
// section's body needs the whole ordered list, so it lives here rather than in
// one test file.
var SectionHeaders = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS", "GLOBAL OPTIONS",
	"RUN OPTIONS", "CHECKS", "REAL BACKEND", "EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// SectionStart is the offset of a section header at the start of a line, or -1.
func SectionStart(help, header string) int {
	if strings.HasPrefix(help, header+"\n") {
		return 0
	}
	if i := strings.Index(help, "\n"+header+"\n"); i >= 0 {
		return i + 1
	}
	return -1
}

// SectionBody is the text between a section's header and the next section.
func SectionBody(t *testing.T, help, header string) string {
	t.Helper()
	at := SectionStart(help, header)
	if at < 0 {
		t.Fatalf("no %s section in:\n%s", header, help)
	}
	body := help[at+len(header)+1:]
	next := len(body)
	for _, other := range SectionHeaders {
		if other == header {
			continue
		}
		if i := SectionStart(body, other); i >= 0 && i < next {
			next = i
		}
	}
	return strings.TrimRight(body[:next], "\n")
}

// RenderedHelp is the root page with the dispatch table's own command
// summaries, which is what `aiboxd help` prints.
func RenderedHelp(t *testing.T, table func() (names, descs []string)) string {
	t.Helper()
	return options.RootHelpWithTable(table)
}

// RootHelp is the root page as the binary renders it: the dispatch table's own
// commands plus the flag sets. Every "the page says X" assertion reads this
// rather than a copy, so a page that stops rendering reds.
func RootHelp(t *testing.T) string {
	t.Helper()
	return options.RootHelp()
}
