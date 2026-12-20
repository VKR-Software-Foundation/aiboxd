package testhelp

import (
	"strings"
	"testing"
)

// OptionRow is one rendered "-flag" row: its spelled name (with the dash) and its
// description.
type OptionRow struct {
	Name string
	Desc string
}

// OptionRowsByFlag parses every "-flag" row out of the rendered page, keyed by the
// flag name without its dash. It reads the RENDERED text, not the flag set, so a
// row that is missing is missing here too.
func OptionRowsByFlag(t *testing.T, page string) map[string]OptionRow {
	t.Helper()
	rows := map[string]OptionRow{}
	for _, header := range []string{"GLOBAL OPTIONS", "RUN OPTIONS"} {
		body := SectionBody(t, page, header)
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "  -") {
				continue
			}
			at := DescriptionColumn(line)
			rest := strings.TrimSpace(line[2:])
			name := rest
			desc := ""
			if at > 0 && at < len(line) {
				name = strings.TrimSpace(line[2:at])
				desc = strings.TrimSpace(line[at:])
			}
			if i := strings.IndexAny(name, " <"); i > 0 {
				name = name[:i]
			}
			rows[strings.TrimPrefix(name, "-")] = OptionRow{Name: name, Desc: desc}
		}
	}
	return rows
}

// DescriptionColumn is the index where a row's description starts: the first
// position after the leading indent at which a run of two or more spaces begins
// the text. -1 means the line has no description column (a heading).
func DescriptionColumn(line string) int {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	for i := indent; i+1 < len(line); i++ {
		if line[i] == ' ' && line[i+1] == ' ' {
			j := i
			for j < len(line) && line[j] == ' ' {
				j++
			}
			return j
		}
	}
	return -1
}
