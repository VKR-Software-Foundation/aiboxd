package render

import (
	"encoding/json"
	"io"
	"strconv"

	"aiboxd/internal/adapters/inbound/cli/ui"
	"aiboxd/internal/domain/sandbox"
)

// This file holds the record/table rendering every verb prints.
//
// It is separate from the verbs because these are the group's output shapes
// rather than any one verb's behaviour: a reader asking "what does a row carry"
// gets one file, and the verbs get to say what they do.

// Record is the machine-readable shape of a sandbox, shared by `list
// -json` and `get -json` so the two cannot describe different facts.
//
// The field names are the stable contract a script reads: one word each, unit
// spelled in the name where the unit is not obvious.
type Record struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Image     string `json:"image"`
	IP        string `json:"ip"`
	MemoryMiB int    `json:"memory_mib"`
	VCPUs     int    `json:"vcpus"`
	Machine   uint64 `json:"machine_ref"`
}

// RecordOf projects a sandbox onto its record.
func RecordOf(sb *sandbox.Sandbox) Record {
	ip := ""
	if att := sb.Attachment(); att != nil {
		ip = att.IP()
	}
	return Record{
		ID:        sb.ID(),
		State:     sb.State().String(),
		Image:     sb.Image().String(),
		IP:        ip,
		MemoryMiB: int(sb.MemoryMiB()),
		VCPUs:     int(sb.VCPUs()),
		Machine:   uint64(sb.MachineRef()),
	}
}

// WriteJSON emits one value as indented JSON followed by a newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// sandboxListHeader is the human table's column set, and the single definition of
// what a row carries. THE ORDER IS FIXED BY THE RENDERER: cliui.Table never pads the
// last column, so a Right-aligned numeric column must not be last — MEMORY and VCPUS
// are Right and sit where something follows them.
//
// CREATED IS DELIBERATELY ABSENT: sandbox.Sandbox has no creation timestamp (no
// CreatedAt and no time.Time), so the column could only be invented here, in the
// adapter, which is exactly where a fact that the domain does not hold must not
// come from.
var sandboxListHeader = []string{"NAME", "STATE", "MEMORY", "VCPUS", "IMAGE", "IP"}

// sandboxListAlign is sandboxListHeader's per-column alignment. The numeric
// columns are Right so their digits line up; the rest are Left.
var sandboxListAlign = []cliui.Align{
	cliui.Left, cliui.Left, cliui.Right, cliui.Right, cliui.Left, cliui.Left,
}

// Row is the human table's row for one sandbox, painted per p.
//
// Only the STATE cell is painted: it is the one cell that says whether the sandbox
// is usable, and a colour anywhere else would compete with it.
func Row(sb *sandbox.Sandbox, p cliui.Painter) []string {
	r := RecordOf(sb)
	return []string{
		r.ID,
		PaintState(r.State, p),
		strconv.Itoa(r.MemoryMiB),
		strconv.Itoa(r.VCPUs),
		r.Image,
		r.IP,
	}
}

// PaintState styles the STATE cell: ready green, stopped dim, failed red. Any other
// state (pending, booting, stopping) is left plain rather than given a colour that
// would claim more than it knows.
func PaintState(state string, p cliui.Painter) string {
	switch state {
	case sandbox.StateReady.String():
		return p.Green(state)
	case sandbox.StateStopped.String():
		return p.Dim(state)
	case sandbox.StateFailed.String():
		return p.Red(state)
	default:
		return state
	}
}

// Table renders rows through cliui.Table, which is where the column
// arithmetic lives: this command owns the column SET, and the renderer owns the
// layout.
func Table(rows [][]string, p cliui.Painter) string {
	return cliui.Table{
		Headers: sandboxListHeader,
		Rows:    rows,
		Align:   sandboxListAlign,
	}.Render(p)
}
