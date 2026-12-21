package cliui

import (
	"io"
	"os"
)

// Painter is the colour policy for one writer, decided once at construction.
//
// It is not a global and has no package-level "am I a terminal" switch: a
// command renders its table through the Painter it was HANDED, so a test renders
// through an off Painter without touching a terminal, and a writer that is not
// os.Stdout never gets escape codes at all.
type Painter struct{ on bool }

// NewPainter builds a Painter with painting explicitly on or off.
func NewPainter(on bool) Painter { return Painter{on: on} }

// On reports whether styles are painted. A caller that builds its own line (a
// progress redraw) asks this rather than re-deriving the policy, so there is one
// answer to "may I write control bytes here".
func (p Painter) On() bool { return p.on }

// PainterFor decides the policy for w.
//
// Colour is OFF when ANY of the following holds, because each is a case where
// an escape code lands somewhere it is not read as a colour:
//
//   - w is not os.Stdout. The identity compare is deliberate: a file, a pipe, a
//     test's bytes.Buffer all fail it, and it needs no TTY probe.
//   - NO_COLOR is PRESENT (no-color.org: presence, not a value — NO_COLOR= is
//     set). That is why presence arrives as its own function: env(string) cannot
//     distinguish "unset" from "empty" with os.Getenv.
//   - TERM=dumb.
//   - w is not a terminal, per isTTY.
//
// The four probes are parameters rather than calls so every branch is testable
// without a terminal; the command's main passes os.Getenv, os.LookupEnv's
// presence closure and a wrapper over IsTerminal.
func PainterFor(w io.Writer, env func(string) string, noColorSet func(string) bool, isTTY func(io.Writer) bool) Painter {
	switch {
	case w != io.Writer(os.Stdout):
		return Painter{}
	case noColorSet("NO_COLOR"):
		return Painter{}
	case env("TERM") == "dumb":
		return Painter{}
	case !isTTY(w):
		return Painter{}
	}
	return Painter{on: true}
}

// The styles. Each returns s unchanged when the Painter is off, and is the
// wrapped string otherwise. Reset follows every style rather than being deferred
// to the end of a line: a row's cells are painted independently, so no cell may
// inherit the previous one's colour.

// Bold paints s bold, for a table's header row.
func (p Painter) Bold(s string) string { return p.wrap("\x1b[1m", s) }

// Green paints s green, for a value that succeeded.
func (p Painter) Green(s string) string { return p.wrap("\x1b[32m", s) }

// Dim paints s dim, for labels and secondary text.
func (p Painter) Dim(s string) string { return p.wrap("\x1b[2m", s) }

// Red paints s red, for a value that failed.
func (p Painter) Red(s string) string { return p.wrap("\x1b[31m", s) }

// wrap is the one place a style is applied, so the off case cannot be forgotten
// by one style and remembered by the others.
func (p Painter) wrap(code, s string) string {
	if !p.on {
		return s
	}
	return code + s + "\x1b[0m"
}
