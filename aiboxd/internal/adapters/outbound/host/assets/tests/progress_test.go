package tests

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// progressTestClock is an injectable clock so no test sleeps.
type progressTestClock struct {
	now time.Time
}

func (c *progressTestClock) Now() time.Time { return c.now }

func (c *progressTestClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// progressChunkReader yields one chunk per Read and calls onRead before each
// one, so a test can advance the clock and observe intermediate rendering.
type progressChunkReader struct {
	chunks [][]byte
	idx    int
	off    int
	onRead func()
}

func (r *progressChunkReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	if r.onRead != nil {
		r.onRead()
	}
	chunk := r.chunks[r.idx]
	n := copy(p, chunk[r.off:])
	r.off += n
	if r.off >= len(chunk) {
		r.idx++
		r.off = 0
	}
	return n, nil
}

// progressSpinnerChars returns the spinner characters that end rendered lines.
func progressSpinnerChars(s string) map[byte]bool {
	seen := map[byte]bool{}
	for _, line := range strings.Split(s, "\r") {
		line = strings.TrimRight(line, " ")
		if line == "" {
			continue
		}
		c := line[len(line)-1]
		if strings.ContainsRune("|/-\\", rune(c)) {
			seen[c] = true
		}
	}
	return seen
}

// TestProgressKnownTotalLineHasPercentBarBytesAndRate pins the TTY known-total
// line shape: label, percentage, bar, byte counts and a rolling rate.
func TestProgressKnownTotalLineHasPercentBarBytesAndRate(t *testing.T) {
	var out bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	p := fetch.NewProgress("kata-static-4.4.0.tar.zst", 238*1024*1024,
		fetch.ProgressConfig{Writer: &out, Mode: fetch.ProgressTTY, Now: clock.Now})
	p.Add(1) // first callback renders immediately
	clock.Advance(500 * time.Millisecond)
	p.Add(112*1024*1024 - 1)

	got := out.String()
	last := got[strings.LastIndex(got, "\r")+1:]
	for _, want := range []string{
		"kata-static-4.4.0.tar.zst", "47%", "[", "]", ">", "112.0/238.0 MB", "MB/s",
	} {
		if !strings.Contains(last, want) {
			t.Errorf("progress line %q does not contain %q", last, want)
		}
	}
}

// TestProgressUnknownTotalOmitsPercentAndBarAndAdvancesSpinner pins the
// unknown-total contract: no percentage, no bar, an advancing spinner.
func TestProgressUnknownTotalOmitsPercentAndBarAndAdvancesSpinner(t *testing.T) {
	var out bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	p := fetch.NewProgress("chunked.bin", 0,
		fetch.ProgressConfig{Writer: &out, Mode: fetch.ProgressTTY, Now: clock.Now})
	for i := 0; i < 5; i++ {
		clock.Advance(200 * time.Millisecond)
		p.Add(1024 * 1024)
	}

	got := out.String()
	if strings.Contains(got, "%") || strings.Contains(got, "[") || strings.Contains(got, "]") {
		t.Errorf("unknown-total progress must omit percentage and bar:\n%q", got)
	}
	if !strings.Contains(got, "MB") || !strings.Contains(got, "MB/s") {
		t.Errorf("unknown-total progress must show bytes and a rate:\n%q", got)
	}
	if seen := progressSpinnerChars(got); len(seen) < 2 {
		t.Errorf("spinner characters seen = %v, want at least 2 advancing values:\n%q", seen, got)
	}
}

// TestProgressNonTTYPlainModeHasNoControlCharsOrBar pins plain mode: no \r, no
// bar, one plain line with byte counts, percentage and rate.
func TestProgressNonTTYPlainModeHasNoControlCharsOrBar(t *testing.T) {
	var out bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	p := fetch.NewProgress("kata.tar.zst", 4<<20,
		fetch.ProgressConfig{Writer: &out, Mode: fetch.ProgressPlain, Now: clock.Now})
	p.Add(2 << 20)
	clock.Advance(5 * time.Second)
	p.Add(2 << 20)

	got := out.String()
	if strings.Contains(got, "\r") {
		t.Errorf("non-TTY progress emitted a carriage return:\n%q", got)
	}
	if strings.ContainsAny(got, "[]") {
		t.Errorf("non-TTY progress emitted a bar:\n%q", got)
	}
	for _, want := range []string{"2.0 MB / 4.0 MB (50%)", "4.0 MB / 4.0 MB (100%)", "/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("plain progress %q does not contain %q", got, want)
		}
	}
}

// TestProgressNonTerminalCharDeviceIsNotTTY: /dev/null is a character device
// (ModeCharDevice) but not a terminal, so auto-detection must not treat it as
// one and emit \r spinner sequences into it.
func TestProgressNonTerminalCharDeviceIsNotTTY(t *testing.T) {
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer devNull.Close()

	p := fetch.NewProgress("x.bin", 100, fetch.ProgressConfig{Writer: devNull})
	if got := progressModeOf(p); got == fetch.ProgressTTY {
		t.Errorf("%s auto-detected as ProgressTTY (%d); a character device that is not a terminal must not be TTY", os.DevNull, got)
	}
	if got := progressModeOf(p); got != fetch.ProgressPlain {
		t.Errorf("%s auto-detected as mode %d, want ProgressPlain (%d)", os.DevNull, got, fetch.ProgressPlain)
	}

	// A pipe is still plain.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()
	if got := progressModeOf(fetch.NewProgress("x.bin", 100, fetch.ProgressConfig{Writer: w})); got != fetch.ProgressPlain {
		t.Errorf("pipe auto-detected as mode %d, want ProgressPlain (%d)", got, fetch.ProgressPlain)
	}
}

// progressModeOf reads the unexported mode field of a Progress so a test can
// observe what detectProgressMode chose without writing to a terminal.
func progressModeOf(p *fetch.Progress) fetch.ProgressMode {
	return fetch.ProgressMode(reflect.ValueOf(p).Elem().FieldByName("mode").Int())
}

// erroringWriter fails every write and counts attempts.
type erroringWriter struct{ calls int }

func (w *erroringWriter) Write(p []byte) (int, error) {
	w.calls++
	return 0, io.ErrClosedPipe
}

// TestProgressWriterFailureDoesNotBreakCopy: a progress writer that errors
// must never fail the transfer, and after the first failed write the renderer
// stops trying (rendering is dead) rather than hammering the broken writer.
func TestProgressWriterFailureDoesNotBreakCopy(t *testing.T) {
	w := &erroringWriter{}
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	p := fetch.NewProgress("x.bin", 100,
		fetch.ProgressConfig{Writer: w, Mode: fetch.ProgressTTY, Now: clock.Now})
	for i := 0; i < 5; i++ {
		clock.Advance(time.Second)
		p.Add(10)
	}
	p.Done()
	if w.calls == 0 {
		t.Fatal("fixture: progress never wrote")
	}
	if w.calls > 1 {
		t.Errorf("progress kept writing to a failing writer: %d attempts, want 1 (then dead)", w.calls)
	}

	// The download still completes and installs the file.
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = rw.Write(body)
	}))
	defer srv.Close()
	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex(body)
	var stdout bytes.Buffer
	deps.Progress = fetch.ProgressConfig{Writer: &erroringWriter{}, Mode: fetch.ProgressTTY, Now: clock.Now}
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("FetchFirecrackerGroup with failing progress writer: %v", err)
	}
	if !strings.Contains(stdout.String(), "installed ") {
		t.Errorf("download did not complete with a failing progress writer:\n%s", stdout.String())
	}
}

// TestProgressInertForBufferWithoutExplicitMode pins the "inert when not a
// TTY and not configured to report" rule.
func TestProgressInertForBufferWithoutExplicitMode(t *testing.T) {
	var out bytes.Buffer
	p := fetch.NewProgress("x.bin", 100, fetch.ProgressConfig{Writer: &out})
	p.Add(50)
	p.Done()
	if out.Len() != 0 {
		t.Errorf("progress wrote to a non-TTY buffer without explicit mode: %q", out.String())
	}

	var nilOut bytes.Buffer
	q := fetch.NewProgress("x.bin", 100, fetch.ProgressConfig{})
	q.Add(50)
	q.Done()
	if nilOut.Len() != 0 {
		t.Errorf("inert renderer wrote %q", nilOut.String())
	}
}

// TestProgressStreamsChunksAndDrawsBeforeCopyCompletes proves the renderer sees
// intermediate callbacks while a chunked copy is still running, rather than
// buffering the stream and reporting only at the end.
func TestProgressStreamsChunksAndDrawsBeforeCopyCompletes(t *testing.T) {
	var out bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	const chunks = 8
	const chunkSize = 1024
	p := fetch.NewProgress("stream.bin", chunks*chunkSize,
		fetch.ProgressConfig{Writer: &out, Mode: fetch.ProgressTTY, Now: clock.Now})

	data := make([][]byte, chunks)
	for i := range data {
		data[i] = bytes.Repeat([]byte{'a'}, chunkSize)
	}
	reads := 0
	src := &progressChunkReader{chunks: data, onRead: func() {
		clock.Advance(200 * time.Millisecond)
		reads++
	}}

	dst := make([]byte, chunkSize)
	r := p.Reader(src)
	total := 0
	intermediate := false
	for {
		n, err := r.Read(dst)
		if n > 0 {
			total += n
			if total < chunks*chunkSize && out.Len() > 0 {
				intermediate = true
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("read: %v", err)
		}
	}
	if total != chunks*chunkSize {
		t.Fatalf("copied %d bytes, want %d", total, chunks*chunkSize)
	}
	if reads != chunks {
		t.Fatalf("reads = %d, want %d", reads, chunks)
	}
	if !intermediate {
		t.Errorf("renderer produced no output before the copy completed; it buffered the stream")
	}
	if redraws := strings.Count(out.String(), "\r"); redraws < 2 {
		t.Errorf("redraws = %d, want intermediate redraws while copying", redraws)
	}
}

// TestProgressThrottlesRedrawsDuringFastCopy pins the time-based throttle: a
// fast copy produces far fewer redraws than Read calls.
func TestProgressThrottlesRedrawsDuringFastCopy(t *testing.T) {
	var out bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)} // never advances
	const readsWant = 1000
	const chunkSize = 64
	chunks := make([][]byte, readsWant)
	for i := range chunks {
		chunks[i] = bytes.Repeat([]byte{'b'}, chunkSize)
	}
	p := fetch.NewProgress("fast.bin", int64(readsWant*chunkSize),
		fetch.ProgressConfig{Writer: &out, Mode: fetch.ProgressTTY, Now: clock.Now})

	reads := 0
	src := &progressChunkReader{chunks: chunks, onRead: func() { reads++ }}
	if _, err := io.Copy(io.Discard, p.Reader(src)); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if reads != readsWant {
		t.Fatalf("reads = %d, want %d", reads, readsWant)
	}
	redraws := strings.Count(out.String(), "\r")
	if redraws < 1 {
		t.Fatalf("redraws = 0, want at least the first line")
	}
	if redraws > 10 {
		t.Errorf("redraws = %d for %d reads; throttle missing (want <= 10)", redraws, reads)
	}
}

// TestProgressClearsLineOnDone pins the clear-before-final-message contract.
func TestProgressClearsLineOnDone(t *testing.T) {
	var out bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	p := fetch.NewProgress("x.bin", 100,
		fetch.ProgressConfig{Writer: &out, Mode: fetch.ProgressTTY, Now: clock.Now})
	p.Add(50)
	if draws := strings.Count(out.String(), "\r"); draws != 1 {
		t.Fatalf("draws = %d, want 1", draws)
	}
	p.Done()
	cleared := out.String()
	if !strings.HasSuffix(cleared, "\r") {
		t.Errorf("Done did not clear the line: %q", cleared)
	}
	after := len(cleared)
	p.Done()
	if out.Len() != after {
		t.Errorf("Done is not idempotent: wrote %d extra bytes", out.Len()-after)
	}
}

// TestFetchDownloadProgressKnownTotal drives the real download helper against a
// server with Content-Length and pins the bar plus the unchanged final line.
func TestFetchDownloadProgressKnownTotal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex(body)

	var stdout, prog bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	deps.Progress = fetch.ProgressConfig{Writer: &prog, Mode: fetch.ProgressTTY, Now: clock.Now}
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("FetchFirecrackerGroup: %v\n%s", err, stdout.String())
	}
	wantLine := fmt.Sprintf("fetched %s (%d bytes)\n", srv.URL, len(body))
	if !strings.Contains(stdout.String(), wantLine) {
		t.Errorf("final fetched line changed or missing; want %q in:\n%s", wantLine, stdout.String())
	}
	if !strings.Contains(stdout.String(), "installed ") {
		t.Errorf("installed lines missing:\n%s", stdout.String())
	}
	got := prog.String()
	for _, want := range []string{"%", "[", "]", "/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("progress output missing %q:\n%q", want, got)
		}
	}
	if !strings.HasSuffix(got, "\r") {
		t.Errorf("progress line was not cleared before the final message:\n%q", got)
	}
}

// TestFetchDownloadProgressUnknownTotal drives the download helper against a
// chunked (ContentLength -1) response and pins the no-percentage/no-bar spinner
// form.
func TestFetchDownloadProgressUnknownTotal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		fl, _ := w.(http.Flusher)
		half := len(body) / 2
		_, _ = w.Write(body[:half])
		if fl != nil {
			fl.Flush()
		}
		_, _ = w.Write(body[half:])
		if fl != nil {
			fl.Flush()
		}
	}))
	defer srv.Close()
	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex(body)

	var stdout, prog bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	deps.Progress = fetch.ProgressConfig{Writer: &prog, Mode: fetch.ProgressTTY, Now: clock.Now}
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("FetchFirecrackerGroup: %v\n%s", err, stdout.String())
	}
	got := prog.String()
	if strings.Contains(got, "%") || strings.Contains(got, "[") || strings.Contains(got, "]") {
		t.Errorf("unknown-total progress must omit percentage and bar:\n%q", got)
	}
	if len(progressSpinnerChars(got)) == 0 {
		t.Errorf("unknown-total progress has no spinner character:\n%q", got)
	}
	if !strings.Contains(got, "/s") {
		t.Errorf("unknown-total progress has no rate:\n%q", got)
	}
	wantLine := fmt.Sprintf("fetched %s (%d bytes)\n", srv.URL, len(body))
	if !strings.Contains(stdout.String(), wantLine) {
		t.Errorf("final fetched line changed or missing; want %q in:\n%s", wantLine, stdout.String())
	}
}

// TestFetchDownloadProgressPlainMode pins non-TTY output from the download
// helper: plain lines only, no carriage return and no bar.
func TestFetchDownloadProgressPlainMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex(body)

	var stdout, prog bytes.Buffer
	clock := &progressTestClock{now: time.Unix(1000, 0)}
	deps.Progress = fetch.ProgressConfig{Writer: &prog, Mode: fetch.ProgressPlain, Now: clock.Now}
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("FetchFirecrackerGroup: %v\n%s", err, stdout.String())
	}
	got := prog.String()
	if strings.Contains(got, "\r") {
		t.Errorf("non-TTY progress emitted a carriage return:\n%q", got)
	}
	if strings.ContainsAny(got, "[]") {
		t.Errorf("non-TTY progress emitted a bar:\n%q", got)
	}
	for _, want := range []string{" / ", "%", "/s"} {
		if !strings.Contains(got, want) {
			t.Errorf("plain progress %q does not contain %q", got, want)
		}
	}
}

// TestFetchProgressInertForBufferWriter pins that the download helper does not
// print progress when the writer is a plain buffer and no mode is configured.
func TestFetchProgressInertForBufferWriter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "assets")
	deps := testArchiveDeps()
	fcTgz := firecrackerArchivePath(dir)
	body := syntheticFirecrackerTgz(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	deps.ArchiveURLs[fcTgz] = srv.URL
	pinSyntheticFirecrackerOutputs(t, deps, dir)
	deps.Pins[fcTgz] = sha256Hex(body)

	var stdout, prog bytes.Buffer
	deps.Progress = fetch.ProgressConfig{Writer: &prog} // auto: buffer is inert
	if err := deps.FetchFirecrackerGroup(dir, false, &stdout); err != nil {
		t.Fatalf("FetchFirecrackerGroup: %v\n%s", err, stdout.String())
	}
	if prog.Len() != 0 {
		t.Errorf("progress wrote to an unconfigured buffer: %q", prog.String())
	}
}
