package cliui

import (
	"io"
	"strings"
)

// Progress is one line of a long-running command's progress: Step rewrites the
// line as the work moves on, Done replaces it with the result.
//
// The zero value is safe and SILENT: no writer, no painting, so Step and Done
// write nothing but Done's plain line into nothing. A caller with nothing to
// report progress to can therefore hold a Progress without a nil check.
//
// It is built for stderr, not stdout, because progress must not enter a command's
// output — a table piped into a file would otherwise carry carriage returns —
// so the TTY decision is the caller's: NewProgress(w, PainterFor(w, ...)) with w
// as os.Stderr. That is why "on" is not decided from os.Stdout here.
type Progress struct {
	w  io.Writer
	on bool
	// last is the width of the label currently on the line, so a shorter one
	// can blank what the longer one left behind. It lives on the struct because
	// a redraw's state is between two calls, and Step therefore has a pointer
	// receiver.
	last int
}

// NewProgress returns a Progress writing to w, painting per p.
func NewProgress(w io.Writer, p Painter) *Progress {
	return &Progress{w: w, on: p.On()}
}

// Step rewrites the line as "\r" + label, padding with spaces to the previous
// label's width. Without the padding a shorter label leaves the tail of the
// longer one on screen, which reads as a corrupted label rather than as progress.
//
// When off, Step writes NOTHING — not even the carriage return, which would
// overwrite the head of a log line already written to stderr.
func (p *Progress) Step(label string) {
	if !p.on || p.w == nil {
		return
	}
	pad := 0
	if p.last > len(label) {
		pad = p.last - len(label)
	}
	_, _ = io.WriteString(p.w, "\r"+label+strings.Repeat(" ", pad))
	if len(label) > p.last {
		p.last = len(label)
	}
}

// Done finishes the line: "\r" + summary + "\n", so the next output starts at
// the margin instead of being glued to the progress text.
//
// When off, Done writes the summary as a PLAIN LINE ("summary\n", no carriage
// return) rather than nothing: a non-TTY run — a log, a file, a CI transcript —
// still has to record that the step completed, and a bare summary line is what
// such a transcript can read.
func (p *Progress) Done(summary string) {
	if p.w == nil {
		return
	}
	if p.on {
		_, _ = io.WriteString(p.w, "\r"+summary+"\n")
		p.last = 0
		return
	}
	_, _ = io.WriteString(p.w, summary+"\n")
}
