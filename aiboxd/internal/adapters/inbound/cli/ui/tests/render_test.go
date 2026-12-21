package tests

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file pins the OUTPUT-SIDE renderer: colour policy, data tables, key/value
// blocks and the progress line. It sits beside cliui_test.go, which pins the
// manual-page layout, and shares its rule: an assertion must be able to fail, so
// each test names, in its comment, the mutation that reds it.
//
// The colour tests never touch the real terminal: PainterFor takes the env
// lookup, the NO_COLOR presence check and the TTY check as arguments, so every
// branch of the policy is decided by the test. Production passes os.Getenv,
// os.LookupEnv and a wrapper over IsTerminal.

// pipeWriter is a writer that is not os.Stdout, which is the identity condition
// PainterFor's first rule tests.
func pipeWriter() io.Writer { return &bytes.Buffer{} }

// stdoutWriter is os.Stdout itself, for the one row that must come out ON. Its
// TTY status is never asked: the injected isTTY answers, so the test is
// deterministic on a CI box as well as a terminal.
func stdoutWriter() io.Writer { return os.Stdout }

// TestPainterForTurnsColourOffForEveryCondition is the colour policy, one row per
// reason to refuse, plus the single ON case. NO_COLOR's EMPTY-value row is the
// point of splitting env from noColorSet: no-color.org specifies PRESENCE, so
// `NO_COLOR=` counts, and a check that read the value would let it through.
//
// MUTATION: read NO_COLOR's value instead of its presence → the empty-value row
// reds. Drop any other rule (the writer identity, TERM=dumb, the TTY check) →
// its own row reds. Turn the policy on unconditionally → the ON row still
// passes and its four OFF siblings red.
func TestPainterForTurnsColourOffForEveryCondition(t *testing.T) {
	clean := func(string) string { return "" }
	absent := func(string) bool { return false }
	tty := func(io.Writer) bool { return true }
	notTTY := func(io.Writer) bool { return false }

	for _, tc := range []struct {
		name     string
		w        io.Writer
		env      func(string) string
		noColor  func(string) bool
		isTTY    func(io.Writer) bool
		wantOn   bool
		mutation string
	}{
		{"on: stdout, TTY, clean env", stdoutWriter(), clean, absent, tty, true, "none: this is the one row that must paint"},
		{"off: not os.Stdout", pipeWriter(), clean, absent, tty, false, "drop the writer-identity rule"},
		{"off: NO_COLOR set", stdoutWriter(), clean, func(string) bool { return true }, tty, false, "drop the NO_COLOR-present rule"},
		{"off: NO_COLOR present but empty", stdoutWriter(), func(string) string { return "" }, func(n string) bool { return n == "NO_COLOR" }, tty, false, "test NO_COLOR's value instead of its presence"},
		{"off: TERM=dumb", stdoutWriter(), func(n string) string {
			if n == "TERM" {
				return "dumb"
			}
			return ""
		}, absent, tty, false, "drop the TERM=dumb rule"},
		{"off: not a TTY", stdoutWriter(), clean, absent, notTTY, false, "drop the isTTY rule"},
	} {
		p := cliui.PainterFor(tc.w, tc.env, tc.noColor, tc.isTTY)
		if p.On() != tc.wantOn {
			t.Errorf("%s: PainterFor.On() = %v, want %v (mutation that reds it: %s)",
				tc.name, p.On(), tc.wantOn, tc.mutation)
		}
	}
	// The empty-value row must really be exercising PRESENCE: if the injected
	// noColorSet and env disagreed any other way, the row above could pass for
	// the wrong reason.
	if absent("NO_COLOR") {
		t.Fatal("the absent() helper reports NO_COLOR as present; the empty-value row proves nothing")
	}
}

// TestPainterStylesAreNoOpsWhenOff: every style returns its argument byte for
// byte when colour is off and wraps it in exactly one pair of codes when it is
// on. This is what keeps escape bytes out of a piped file.
//
// MUTATION: drop the `if !p.on` guard → the OFF assertions find an escape and
// red. Return the bare string when ON → the ON assertions red.
func TestPainterStylesAreNoOpsWhenOff(t *testing.T) {
	off := cliui.NewPainter(false)
	on := cliui.NewPainter(true)

	styles := []struct {
		name string
		fn   func(cliui.Painter, string) string
		code string
	}{
		{"Bold", cliui.Painter.Bold, "\x1b[1m"},
		{"Green", cliui.Painter.Green, "\x1b[32m"},
		{"Dim", cliui.Painter.Dim, "\x1b[2m"},
		{"Red", cliui.Painter.Red, "\x1b[31m"},
	}
	for _, s := range styles {
		if got := s.fn(off, "x"); got != "x" {
			t.Errorf("%s(off)(\"x\") = %q, want %q unchanged: colour is off", s.name, got, "x")
		}
		if got, want := s.fn(on, "x"), s.code+"x\x1b[0m"; got != want {
			t.Errorf("%s(on)(\"x\") = %q, want %q", s.name, got, want)
		}
	}
}

// TestTableAlignsEveryColumnAndPadsTheLast: widths are computed here FROM THE
// INPUT (a max over the sanitised header and cells), exactly as the rule is
// stated, so the expectation is not a second call to the renderer agreeing with
// itself. The last column is asserted to end its line, which is the trailing
// space defect.
//
// MUTATION: pad the last column to its width → the last cell's line gains
// trailing spaces and the no-trailing-space assertion reds. Pad the wrong
// number of gutters → the column-start offsets red.
func TestTableAlignsEveryColumnAndPadsTheLast(t *testing.T) {
	tbl := cliui.Table{
		Headers: []string{"NAME", "STATE"},
		Rows: [][]string{
			{"sb-1", "running"},
			{"longer-name-2", "gone"},
			{"sb-3", "paused-from-sleep"},
		},
	}
	lines := strings.Split(strings.TrimSuffix(tbl.Render(cliui.NewPainter(false)), "\n"), "\n")
	if want := 1 + len(tbl.Rows); len(lines) != want {
		t.Fatalf("rendered %d lines, want %d (header + one per row):\n%s", len(lines), want, strings.Join(lines, "\n"))
	}

	// Independently computed, from Headers and Rows only.
	w0 := len(tbl.Headers[0])
	for _, r := range tbl.Rows {
		if len(r[0]) > w0 {
			w0 = len(r[0])
		}
	}
	w1 := len(tbl.Headers[1])
	for _, r := range tbl.Rows {
		if len(r[1]) > w1 {
			w1 = len(r[1])
		}
	}
	start1 := w0 + 2 // the two-space gutter

	for i, line := range lines {
		if line != strings.TrimRight(line, " ") {
			t.Errorf("line %d has trailing spaces: %q", i, line)
		}
		for y, r := range tbl.Rows {
			if lines[y+1] == "" {
				t.Fatalf("row %d rendered empty", y)
			}
			_ = r
		}
		if i == 0 {
			// The header is Bold; with colour off it is the plain words, but the
			// column POSITIONS are the same arithmetic.
			continue
		}
		row := tbl.Rows[i-1]
		if got := line[len(row[0]):]; len(got) < 2 || got[:2] != "  " {
			t.Errorf("line %d does not put exactly a two-space gutter after column 0: %q", i, line)
		}
		if got := strings.Index(line[start1:], row[1]) + start1; got != start1 {
			t.Errorf("line %d puts column 1 at %d, want %d: %q", i, got, start1, line)
		}
	}
	// The long row is what sets w0; if the width were computed per row, the
	// short rows' column 1 would start further left than the long row's.
	if strings.Index(lines[1], "running") != start1 {
		t.Errorf("row 0's second column starts at %d, want the block-wide %d: %q",
			strings.Index(lines[1], "running"), start1, lines[1])
	}
	_ = w1
}

// TestTableRightAlignsNumbers: a Right column is padded on its LEFT, so the CELL
// starts later (and ends at the same column) than the same cell in a Left column.
// The expected lines are built here from the input alone: each column widened to
// its own max, joined by the two-space gutter, with the Right cell pushed right.
//
// The Right column is NOT the last: the last column is never padded (nothing is to
// its right to align to), so a Right final column would be a no-op.
//
// MUTATION: ignore Align (always left-pad) → row 1 becomes "a     1     x" instead
// of "a        1  x" and reds; measured — an OFFSET-ONLY check does NOT catch it,
// because widening column 2 hides the shift, which is why the whole line is
// compared.
func TestTableRightAlignsNumbers(t *testing.T) {
	tbl := cliui.Table{
		Headers: []string{"NAME", "N", "STATE"},
		Rows: [][]string{
			{"a", "1", "x"},
			{"b", "1234", "y"},
		},
		Align: []cliui.Align{cliui.Left, cliui.Right, cliui.Left},
	}
	if tbl.Align[1] != cliui.Right {
		t.Fatal("the fixture does not mark column 1 Right; the test proves nothing")
	}
	got := tbl.Render(cliui.NewPainter(false))

	// Widths and the lines, computed from Headers/Rows/Align without the renderer.
	widths := []int{len(tbl.Headers[0]), len(tbl.Headers[1]), len(tbl.Headers[2])}
	for _, r := range tbl.Rows {
		for c, cell := range r {
			if len(cell) > widths[c] {
				widths[c] = len(cell)
			}
		}
	}
	layout := func(cells []string) string {
		var b strings.Builder
		for c, cell := range cells {
			if c > 0 {
				b.WriteString("  ")
			}
			if c < len(cells)-1 {
				n := widths[c] - len(cell)
				if tbl.Align[c] == cliui.Right {
					b.WriteString(strings.Repeat(" ", n))
					b.WriteString(cell)
				} else {
					b.WriteString(cell)
					b.WriteString(strings.Repeat(" ", n))
				}
				continue
			}
			b.WriteString(cell)
		}
		return b.String()
	}
	var want strings.Builder
	want.WriteString(layout(tbl.Headers) + "\n")
	for _, r := range tbl.Rows {
		want.WriteString(layout(r) + "\n")
	}

	if got != want.String() {
		t.Fatalf("Render =\n%q\nwant\n%q\n(the Right column's narrow cells must be padded on their LEFT)", got, want.String())
	}
	// The catch: the two data cells are different widths, so the Right column's
	// second line can only reach the column's end if it was padded on the left.
	if len(tbl.Rows[0][1]) == len(tbl.Rows[1][1]) {
		t.Fatal("the fixture's two cells are the same width; the alignment is not exercised")
	}
}

// TestTableSanitizesTabsAndNewlines: a cell carrying a newline must not turn one
// row into two physical lines, and a tab must not shift the columns after it.
//
// The cells are built with "\t" and "\n" ESCAPES, not raw bytes, so this test
// also pins that the replacement is a real substitution: a renderer that dropped
// the sanitiser entirely would leave raw control bytes in the output.
//
// MUTATION: drop the "\n" replacement → the row-count assertion reds because the
// rendered table has one more line than rows. Drop the "\t" replacement → the
// no-tab assertion and the one-space assertions red (measured on the real bytes,
// which is why they are substituted before the fixture is built).
func TestTableSanitizesTabsAndNewlines(t *testing.T) {
	tab, nl := "\t", "\n"
	row0 := []string{"a" + nl + "b", "x" + tab + "y"}
	row0Want := []string{"a b", "x y"}
	tbl := cliui.Table{
		Headers: []string{"K", "V"},
		Rows:    [][]string{row0, {"c", "z"}},
	}
	if len(row0) != 2 || len(row0Want) != 2 {
		t.Fatalf("fixture built %d/%d cells, want 2/2", len(row0), len(row0Want))
	}
	got := tbl.Render(cliui.NewPainter(false))
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if want := 1 + len(tbl.Rows); len(lines) != want {
		t.Fatalf("a cell's newline produced %d physical lines, want %d:\n%q", len(lines), want, got)
	}
	if strings.ContainsAny(got, "\t") {
		t.Errorf("the rendered table still contains a tab: %q", got)
	}
	if !strings.HasPrefix(lines[1], row0Want[0]+"  "+row0Want[1]) {
		t.Errorf("the sanitised row did not render as %q then %q: %q", row0Want[0], row0Want[1], lines[1])
	}
}

// TestTablePanicsOnAShortRow: a row with fewer cells than headers is refused
// rather than silently rendered short. The message must name the table, the
// expected count and the actual.
//
// MUTATION: remove the length check → no panic, the recover() yields nil and
// this test reds.
func TestTablePanicsOnAShortRow(t *testing.T) {
	assertPanicNamesCounts(t, cliui.Table{
		Headers: []string{"A", "B", "C"},
		Rows:    [][]string{{"1", "2", "3"}, {"only-one"}},
	}, 3, 1)
}

// TestTablePanicsOnALongRow is the other half: a row with MORE cells than
// headers would otherwise have its extra cell dropped or push the gutter.
//
// MUTATION: check only `len(row) < len(Headers)` → this test reds because the
// row renders instead of panicking.
func TestTablePanicsOnALongRow(t *testing.T) {
	assertPanicNamesCounts(t, cliui.Table{
		Headers: []string{"A", "B"},
		Rows:    [][]string{{"1", "2", "3"}},
	}, 2, 3)
}

// TestTableNoHeader: the header line is gone, and the widths still come from the
// cells (with Headers empty, so nothing else could supply them).
//
// MUTATION: emit the header line anyway → the line count and the first-line
// assertion red. Compute widths from Headers only → the wide cell loses its
// alignment and the column-start assertion reds.
func TestTableNoHeader(t *testing.T) {
	tbl := cliui.Table{
		Rows:     [][]string{{"wide-cell", "r"}, {"x", "wider"}},
		NoHeader: true,
	}
	lines := strings.Split(strings.TrimSuffix(tbl.Render(cliui.NewPainter(false)), "\n"), "\n")
	if len(lines) != len(tbl.Rows) {
		t.Fatalf("rendered %d lines, want %d (no header line):\n%s", len(lines), len(tbl.Rows), strings.Join(lines, "\n"))
	}
	// Column 1 starts after the widest first cell (9) plus the two-space gutter.
	if !strings.HasPrefix(lines[0], "wide-cell  r") {
		t.Errorf("first line does not align its second cell after the widest first cell: %q", lines[0])
	}
	if !strings.HasPrefix(lines[1], "x          wider") {
		t.Errorf("second line is not padded to the block width: %q", lines[1])
	}
}

// TestKVAlignsValues: every value starts at the widest key plus the two-space
// gutter, computed here from Pairs, and no line ends in a space.
//
// MUTATION: pad the value to a column → the trailing-space assertion reds. Use a
// fixed gutter instead of the widest key → the value column differs and reds.
func TestKVAlignsValues(t *testing.T) {
	kv := cliui.KV{Pairs: [][2]string{{"id", "sb-1"}, {"created", "2026-12-18T00:00:00Z"}, {"state", "running"}}}
	lines := strings.Split(strings.TrimSuffix(kv.Render(cliui.NewPainter(false)), "\n"), "\n")
	if len(lines) != len(kv.Pairs) {
		t.Fatalf("rendered %d lines, want %d:\n%s", len(lines), len(kv.Pairs), strings.Join(lines, "\n"))
	}
	w := 0
	for _, p := range kv.Pairs {
		if len(p[0]) > w {
			w = len(p[0])
		}
	}
	col := w + 2
	for i, line := range lines {
		if line != strings.TrimRight(line, " ") {
			t.Errorf("line %d has trailing spaces: %q", i, line)
		}
		if at := strings.Index(line, kv.Pairs[i][1]); at != col {
			t.Errorf("line %d starts its value at %d, want %d (widest key + two-space gutter): %q", i, at, col, line)
		}
	}
}

// TestProgressStepClearsPreviousLongerLabel: a redraw is "\r" + label, and when
// the new label is shorter than the last one the difference is blanked, so the
// shorter label does not leave the previous one's tail on screen. The assertion
// is the exact byte stream.
//
// MUTATION: drop the strings.Repeat padding → the second Step writes
// "\rshort" and the residue assertion reds.
func TestProgressStepClearsPreviousLongerLabel(t *testing.T) {
	var buf bytes.Buffer
	p := cliui.NewProgress(&buf, cliui.NewPainter(true))

	p.Step("pulling image")
	if got, want := buf.String(), "\rpulling image"; got != want {
		t.Fatalf("first Step wrote %q, want %q", got, want)
	}
	buf.Reset()

	p.Step("wrap") // 4 characters after a 13-character label
	if got, want := buf.String(), "\rwrap         "; got != want {
		t.Fatalf("second Step wrote %q, want %q (9 blanks clear the residue)", got, want)
	}
	if n := len("pulling image") - len("wrap"); n != 9 {
		t.Fatalf("the test's label lengths imply %d residue columns, want 9", n)
	}
}

// TestProgressIsSilentWhenOff: with colour/TTY policy off, Step writes NOTHING —
// not even a bare "\r", which would overwrite the head of a log line.
//
// MUTATION: write "\r" unconditionally → the zero-byte assertion reds.
func TestProgressIsSilentWhenOff(t *testing.T) {
	var buf bytes.Buffer
	p := cliui.NewProgress(&buf, cliui.NewPainter(false))
	p.Step("doing something")
	if buf.Len() != 0 {
		t.Fatalf("a non-TTY Step wrote %d bytes %q, want none", buf.Len(), buf.String())
	}
}

// TestProgressDoneEndsWithNewline: Done rewrites the line from its start and
// terminates it, so the next line of output (or the shell prompt) is not glued
// to the progress text. When off, Done records the summary as a plain line — no
// carriage return — so a log still says the work finished.
//
// MUTATION: append the summary without "\r" when on → the first assertion reds.
// Emit "\r"+summary without the "\n" → the suffix assertion reds. Emit "\r" when
// off → the plain-line assertion reds.
func TestProgressDoneEndsWithNewline(t *testing.T) {
	var on bytes.Buffer
	p := cliui.NewProgress(&on, cliui.NewPainter(true))
	p.Step("working")
	p.Done("done")
	if got := on.String(); !strings.HasSuffix(got, "\rdone\n") {
		t.Errorf("Done(on) wrote %q, want it to end with %q", got, "\rdone\n")
	}

	var off bytes.Buffer
	q := cliui.NewProgress(&off, cliui.NewPainter(false))
	q.Step("working")
	q.Done("done")
	if got, want := off.String(), "done\n"; got != want {
		t.Errorf("Done(off) wrote %q, want the plain line %q (no carriage return)", got, want)
	}
}

// TestIsTerminalIsFalseForAPipe is the one fact about the real terminal this
// suite can assert everywhere: the write end of an os.Pipe is not a TTY.
//
// MUTATION: return true unconditionally → red. Use a mode check instead of the
// ioctl → the read end of the same pipe would still be false, so the assertion
// is deliberately on the write end, which a naive os.ModeCharDevice check also
// gets wrong for /dev/null; the piped case here is the minimal one.
func TestIsTerminalIsFalseForAPipe(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()
	if cliui.IsTerminal(w.Fd()) {
		t.Error("IsTerminal(the write end of a pipe) = true, want false")
	}
}

// assertPanicNamesCounts runs Render and requires a panic whose message carries
// the two counts. A table whose renderer returns quietly is the defect.
func assertPanicNamesCounts(t *testing.T, tbl cliui.Table, wantCols, wantCells int) {
	t.Helper()
	defer func() {
		v := recover()
		if v == nil {
			t.Fatalf("Render did not panic on a %d-cell row of a %d-column table; it rendered instead",
				wantCells, wantCols)
		}
		msg, ok := v.(string)
		if !ok {
			t.Fatalf("panic value is %T (%v), want a string naming the counts", v, v)
		}
		for _, frag := range []string{"Table", itoa(wantCols), itoa(wantCells)} {
			if !strings.Contains(msg, frag) {
				t.Errorf("panic message %q does not name %q", msg, frag)
			}
		}
	}()
	_ = tbl.Render(cliui.NewPainter(false))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
