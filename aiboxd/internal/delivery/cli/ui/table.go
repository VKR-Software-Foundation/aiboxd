package cliui

import (
	"fmt"
	"strings"
)

// Align is a column's horizontal alignment. The zero value is Left, so a Table
// that names no alignment gets the common case.
type Align int

const (
	// Left pads a short cell on the right (the default).
	Left Align = iota
	// Right pads a short cell on the left, so numbers' digits line up.
	Right
)

// Table is a data table: a header row and rows of cells, rendered as fixed-width
// columns.
//
// It is SEPARATE from Columns (cliui.go), which lays out label/description pairs
// for a manual page. Columns pads every column EXCEPT the last, and pads with a
// minimum of one space, because a description is free prose that runs to the
// margin. A data table's last column must end its line with no trailing spaces
// (an operator copies a cell out of the output), and every column but the last
// is padded to a width the whole block agrees on. Sharing the two would force one
// of the rules onto the other.
type Table struct {
	// Headers names the columns, and their count IS the table's width: a row of
	// any other length is refused rather than rendered short or long.
	Headers []string
	// Rows are the cells. Each must have len(Headers) entries.
	Rows [][]string
	// Align is per column; a missing or short entry means Left.
	Align []Align
	// NoHeader suppresses the header LINE. Headers still participate in the
	// widths when present, because the column names are what the block is
	// aligned for even when the line is not printed.
	NoHeader bool
}

// Render lays the table out and returns it with exactly one trailing newline.
//
// Each cell is sanitised before it is measured: a tab, a carriage return or a
// newline becomes one space. A cell carrying a newline would otherwise turn one
// row into two physical lines and break the column arithmetic for everything
// below it, which is the failure this renderer exists to make impossible.
//
// Column widths are the max over the sanitised header (unless NoHeader, but see
// Headers) and every sanitised cell; columns are separated by a two-space gutter
// and the last column is never padded. The header is painted AFTER padding, so
// escape codes cannot enter the width arithmetic.
//
// A row whose length differs from len(Headers) panics, naming the table, the
// expected count and the actual: a silently misrendered row is worse than a
// crash, because it is read as data.
func (t Table) Render(p Painter) string {
	width := len(t.Headers)
	if width == 0 {
		// With no headers to name the columns, the widest row does. Ragged rows
		// are refused below rather than measured against each other.
		for r, row := range t.Rows {
			if r == 0 || len(row) > width {
				width = len(row)
			}
		}
	}

	widths := make([]int, width)
	for c, header := range t.Headers {
		widths[c] = len(sanitizeCell(header))
	}

	rows := make([][]string, len(t.Rows))
	for r, row := range t.Rows {
		if len(row) != width {
			panic(fmt.Sprintf("cliui.Table: row %d has %d cells, want %d (one per header)",
				r, len(row), width))
		}
		cells := make([]string, len(row))
		for c, cell := range row {
			cells[c] = sanitizeCell(cell)
			if len(cells[c]) > widths[c] {
				widths[c] = len(cells[c])
			}
		}
		rows[r] = cells
	}

	var b strings.Builder
	if !t.NoHeader {
		headers := make([]string, len(t.Headers))
		for c, header := range t.Headers {
			headers[c] = sanitizeCell(header)
		}
		b.WriteString(t.line(p.Bold, headers, widths))
	}
	for _, cells := range rows {
		b.WriteString(t.line(nil, cells, widths))
	}
	return b.String()
}

// line renders one row: each column padded to its width and separated by the
// two-space gutter, with the last column emitted bare. paint, when non-nil, is
// applied to each padded cell — after the padding, so the codes are outside the
// measured width.
func (t Table) line(paint func(string) string, cells []string, widths []int) string {
	var b strings.Builder
	for c, cell := range cells {
		if c > 0 {
			b.WriteString("  ")
		}
		padded := cell
		if c < len(cells)-1 {
			padded = pad(cell, widths[c], t.alignOf(c))
		}
		if paint != nil {
			padded = paint(padded)
		}
		b.WriteString(padded)
	}
	b.WriteString("\n")
	return b.String()
}

// alignOf is the column's alignment, treating a short Align slice as Left.
func (t Table) alignOf(c int) Align {
	if c < len(t.Align) {
		return t.Align[c]
	}
	return Left
}

// pad widens cell to width with spaces on the side the alignment names.
func pad(cell string, width int, a Align) string {
	if n := width - len(cell); n > 0 {
		if a == Right {
			return strings.Repeat(" ", n) + cell
		}
		return cell + strings.Repeat(" ", n)
	}
	return cell
}

// sanitizeCell makes a cell one line: tab, carriage return and newline each
// become a single space. The replacement is per byte, not strings.Fields, so a
// cell's own spacing survives.
func sanitizeCell(s string) string {
	return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(s)
}
