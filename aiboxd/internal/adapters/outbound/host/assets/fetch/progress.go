package fetch

import (
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// ProgressMode selects how transfer progress is rendered.
type ProgressMode int

const (
	// ProgressAuto renders in-place on a terminal, plain periodic lines on a
	// non-terminal *os.File (pipe, log file), and nothing for any other writer
	// such as a bytes.Buffer in a test.
	ProgressAuto ProgressMode = iota
	// ProgressTTY forces in-place \r rendering.
	ProgressTTY
	// ProgressPlain forces plain periodic lines with no control characters.
	ProgressPlain
	// ProgressOff disables rendering.
	ProgressOff
)

// ProgressConfig configures a transfer progress renderer. The zero value is
// inert.
type ProgressConfig struct {
	// Writer receives progress; nil disables reporting.
	Writer io.Writer
	// Mode selects rendering; ProgressAuto detects from Writer.
	Mode ProgressMode
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

const (
	progressTTYInterval   = 100 * time.Millisecond
	progressPlainInterval = 5 * time.Second
	progressTTYWindow     = 2 * time.Second
	progressPlainWindow   = 10 * time.Second
	progressBarWidth      = 20
)

var progressSpinner = [...]string{"|", "/", "-", "\\"}

type progressSample struct {
	at    time.Time
	bytes int64
}

// Progress renders the progress of one streamed transfer. It counts bytes as
// they are read and throttles redraws by time.
type Progress struct {
	label  string
	total  int64
	writer io.Writer
	mode   ProgressMode
	now    func() time.Time

	lastDraw time.Time
	started  bool
	cleared  bool
	dead     bool
	bytes    int64
	draws    int
	lastLen  int
	samples  []progressSample
}

// NewProgress returns a renderer for label with total known bytes (<=0 means
// unknown). A nil Writer yields an inert renderer.
func NewProgress(label string, total int64, cfg ProgressConfig) *Progress {
	p := &Progress{
		label:  label,
		total:  total,
		writer: cfg.Writer,
		mode:   cfg.Mode,
		now:    cfg.Now,
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.mode == ProgressAuto {
		p.mode = detectProgressMode(p.writer)
	}
	if p.writer == nil {
		p.mode = ProgressOff
	}
	return p
}

// detectProgressMode classifies the writer: a terminal is in-place, any other
// *os.File (pipe, log file, /dev/null) is plain, and anything else is inert.
// For the production stderr this is os.Stderr.Stat() plus a TCGETS ioctl.
func detectProgressMode(w io.Writer) ProgressMode {
	f, ok := w.(*os.File)
	if !ok {
		return ProgressOff
	}
	fi, err := f.Stat()
	if err != nil {
		return ProgressOff
	}
	if fi.Mode()&os.ModeCharDevice != 0 && isTerminal(f) {
		return ProgressTTY
	}
	return ProgressPlain
}

// isTerminal reports whether f is a terminal. It asks the kernel with the
// TCGETS ioctl and a NULL destination: a tty's ioctl tries to copy the termios
// to user space and fails with EFAULT, while a non-terminal fd (pipe, /dev/null,
// regular file) fails with ENOTTY before any copy. Using a NULL pointer keeps
// the check free of `unsafe` (forbidden by this slice's import guard) and of
// golang.org/x/sys (not a dependency).
func isTerminal(f *os.File) bool {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCGETS, 0)
	return errno == syscall.EFAULT
}

// Reader wraps r so bytes read are reported as they stream through. Nothing is
// buffered; an inert renderer returns r unchanged.
func (p *Progress) Reader(r io.Reader) io.Reader {
	if p.mode == ProgressOff {
		return r
	}
	return &progressReader{p: p, r: r}
}

type progressReader struct {
	p *Progress
	r io.Reader
}

func (r *progressReader) Read(b []byte) (int, error) {
	n, err := r.r.Read(b)
	if n > 0 {
		r.p.Add(int64(n))
	}
	return n, err
}

// Add records n transferred bytes and redraws when the throttle allows.
func (p *Progress) Add(n int64) {
	if n <= 0 || p.mode == ProgressOff || p.dead {
		return
	}
	p.bytes += n
	now := p.now()
	interval := progressTTYInterval
	if p.mode == ProgressPlain {
		interval = progressPlainInterval
	}
	if p.started && now.Sub(p.lastDraw) < interval {
		return
	}
	p.started = true
	p.lastDraw = now
	p.draw(now)
}

// Done clears the in-place line (if one was drawn) so the next message starts
// on a clean line. It is safe to call more than once.
func (p *Progress) Done() {
	if p.mode != ProgressTTY || p.lastLen == 0 || p.cleared || p.dead {
		return
	}
	p.cleared = true
	p.write("\r" + strings.Repeat(" ", p.lastLen) + "\r")
}

// write emits progress text and records rendering as dead on the first error:
// a broken progress writer must never fail the transfer, and there is no point
// hammering it again.
func (p *Progress) write(s string) {
	if p.dead {
		return
	}
	if _, err := io.WriteString(p.writer, s); err != nil {
		p.dead = true
	}
}

func (p *Progress) draw(now time.Time) {
	rate := p.rate(now)
	switch p.mode {
	case ProgressTTY:
		line := p.ttyLine(rate)
		if pad := p.lastLen - len(line); pad > 0 {
			line += strings.Repeat(" ", pad)
		}
		p.lastLen = len(line)
		p.write("\r" + line)
	case ProgressPlain:
		p.write(p.plainLine(rate) + "\n")
	}
	p.draws++
}

func (p *Progress) ttyLine(rate float64) string {
	if p.total > 0 {
		pct := percentOf(p.bytes, p.total)
		cur, tot := formatPair(p.bytes, p.total)
		return fmt.Sprintf("%s   %d%% [%s] %s/%s  %s/s",
			p.label, pct, progressBar(pct), cur, tot, formatSize(rate))
	}
	spin := progressSpinner[p.draws%len(progressSpinner)]
	return fmt.Sprintf("%s  %s  %s/s %s",
		p.label, formatSize(float64(p.bytes)), formatSize(rate), spin)
}

func (p *Progress) plainLine(rate float64) string {
	if p.total > 0 {
		pct := percentOf(p.bytes, p.total)
		return fmt.Sprintf("%s / %s (%d%%) %s/s",
			formatSize(float64(p.bytes)), formatSize(float64(p.total)), pct, formatSize(rate))
	}
	spin := progressSpinner[p.draws%len(progressSpinner)]
	return fmt.Sprintf("%s  %s/s %s",
		formatSize(float64(p.bytes)), formatSize(rate), spin)
}

// rate is the transfer speed over the rolling window ending at now, so it
// reflects current speed rather than the whole-copy average.
func (p *Progress) rate(now time.Time) float64 {
	window := progressTTYWindow
	if p.mode == ProgressPlain {
		window = progressPlainWindow
	}
	cutoff := now.Add(-window)
	kept := p.samples[:0]
	for _, s := range p.samples {
		if s.at.After(cutoff) {
			kept = append(kept, s)
		}
	}
	p.samples = append(kept, progressSample{at: now, bytes: p.bytes})
	if len(p.samples) < 2 {
		return 0
	}
	oldest := p.samples[0]
	dt := now.Sub(oldest.at).Seconds()
	if dt <= 0 {
		return 0
	}
	return float64(p.bytes-oldest.bytes) / dt
}

func percentOf(cur, total int64) int {
	pct := int(cur * 100 / total)
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
}

func progressBar(pct int) string {
	fill := pct * progressBarWidth / 100
	if fill > progressBarWidth {
		fill = progressBarWidth
	}
	if fill <= 0 {
		return strings.Repeat(" ", progressBarWidth)
	}
	return strings.Repeat("=", fill-1) + ">" + strings.Repeat(" ", progressBarWidth-fill)
}

// formatPair formats a current/total pair in the unit of the total.
func formatPair(cur, total int64) (string, string) {
	div, unit := sizeUnit(float64(total))
	return fmt.Sprintf("%.1f", float64(cur)/div),
		fmt.Sprintf("%.1f %s", float64(total)/div, unit)
}

func formatSize(v float64) string {
	div, unit := sizeUnit(v)
	return fmt.Sprintf("%.1f %s", v/div, unit)
}

func sizeUnit(v float64) (float64, string) {
	switch {
	case v >= 1<<30:
		return 1 << 30, "GB"
	case v >= 1<<20:
		return 1 << 20, "MB"
	case v >= 1<<10:
		return 1 << 10, "KB"
	default:
		return 1, "B"
	}
}
