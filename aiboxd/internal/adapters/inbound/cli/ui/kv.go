package cliui

import "strings"

// KV is a block of labelled values: one "key value" per line, the values all
// starting at the same column so a block of resource facts reads as a block.
//
// It is a Table with two columns, one row per pair and no header — but it earns
// its own type because the gutter rule differs: a value is never padded, since
// the value is the end of the line and a trailing space is invisible data. Static
// fields are a common enough shape that spelling them as a headless Table with
// [][]string{...} would put the intent in the reader's head instead of the code.
type KV struct{ Pairs [][2]string }

// Render lays the block out: each key left-aligned to the widest sanitised key,
// a two-space gutter, then the value unpadded. Keys are painted Dim. Every line,
// including the last, ends with a newline.
//
// Keys are sanitised by the same rule as a Table cell, so a key carrying a
// newline cannot split its line.
func (k KV) Render(p Painter) string {
	width := 0
	for _, pair := range k.Pairs {
		if n := len(sanitizeCell(pair[0])); n > width {
			width = n
		}
	}

	var b strings.Builder
	for _, pair := range k.Pairs {
		key := pad(sanitizeCell(pair[0]), width, Left)
		b.WriteString(p.Dim(key))
		b.WriteString("  ")
		b.WriteString(sanitizeCell(pair[1]))
		b.WriteString("\n")
	}
	return b.String()
}
