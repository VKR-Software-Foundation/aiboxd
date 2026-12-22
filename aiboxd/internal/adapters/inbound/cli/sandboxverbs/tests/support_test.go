package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	svinvoke "aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"aiboxd/internal/adapters/outbound/fake"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// This file is `aiboxd sandbox-dev`: a command GROUP that drives workloads through
// the domain use cases, in process. It is a second ADAPTER over the application seam,
// beside internal/adapters/inbound/daemon, and the tests below keep it that way.
//
// Every test names the mutation it catches. The four that matter most:
//
//	1. a verb dispatched and undocumented, derived from the command TABLE rather
//	   than from a list somebody remembered to update;
//	2. create dropping one of the flags it parsed, so a -vcpus reached nothing;
//	3. -backend defaulting to real, or a real run falling back to the doubles;
//	4. exec collapsing the guest's exit code to 0.
//
// THE PROCESS-BOUNDARY PROBLEM these tests work around honestly: sandbox.Repo is the
// in-process catalogue, so a second `aiboxd` process has an EMPTY repo and
// cannot `exec`, `get` or `stop` the sandbox its predecessor created. Every
// workflow assertion therefore builds the whole workflow in ONE process, through
// the verb table — which is the code path that exists.

// jsonRecord is the JSON object `list -json` and `get -json` emit, as THIS test
// decodes it. It is defined here, independently of the production struct: a field
// dropped from the production shape must fail to decode into this one, which is
// the whole point of asserting the JSON half.
type jsonRecord struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Image  string `json:"image"`
	IP     string `json:"ip"`
	Memory int    `json:"memory_mib"`
	VCPUs  int    `json:"vcpus"`
}

// decodeRecords decodes the JSON array `list -json` prints.
func decodeRecords(t *testing.T, out string) []jsonRecord {
	t.Helper()
	var recs []jsonRecord
	if err := json.Unmarshal([]byte(out), &recs); err != nil {
		t.Fatalf("list -json is not a JSON array of records: %v\n%s", err, out)
	}
	return recs
}

// decodeRecord decodes the single JSON object `get -json` prints.
func decodeRecord(t *testing.T, out string) jsonRecord {
	t.Helper()
	var rec jsonRecord
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatalf("get -json is not a JSON object: %v\n%s", err, out)
	}
	return rec
}

// --- 4b. exec streams, and it does not reorder the two streams ------------

// chunkLog records the order in which chunks reach the CLI's writers across
// BOTH streams. Ordering is read from the shared log, not from timestamps: the
// scripted stream produces its next chunk only after the previous write is
// observed, so the order is fixed by the gates rather than by the scheduler.
type chunkLog struct {
	mu     sync.Mutex
	chunks []string
}

func (l *chunkLog) add(chunk string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.chunks = append(l.chunks, chunk)
}

func (l *chunkLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.chunks...)
}

// recordingWriter is an io.Writer that records what was written to one stream
// and reports each chunk to onWrite, which lets a scripted producer gate the
// next chunk on the verb actually having forwarded this one.
type recordingWriter struct {
	log     *chunkLog
	mu      sync.Mutex
	buf     bytes.Buffer
	writes  int
	onWrite func(string)
}

func newRecordingWriter(log *chunkLog, onWrite func(string)) *recordingWriter {
	return &recordingWriter{log: log, onWrite: onWrite}
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	w.writes++
	w.mu.Unlock()
	if w.log != nil {
		w.log.add(string(p))
	}
	if w.onWrite != nil {
		w.onWrite(string(p))
	}
	return n, err
}

// all is everything written, in order.
func (w *recordingWriter) all() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// count is how many separate Writes arrived.
func (w *recordingWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

// hangGuard bounds a wait in a scripted producer so a broken verb fails the
// suite instead of hanging it. It never decides a pass: a correct verb unblocks
// the gate immediately, and the producer records its own failure flag when the
// guard fires.
const hangGuard = 5 * time.Second

// awaitWrite waits until the writer reports that the chunk was forwarded.
func awaitWrite(ctx context.Context, gate <-chan struct{}) bool {
	select {
	case <-gate:
		return true
	case <-ctx.Done():
		return false
	case <-time.After(hangGuard):
		return false
	}
}

// --- S4: list/get render through ui.Table, and -q prints bare ids ------

// sandboxColumns is the human table's column set ASSERTED INDEPENDENTLY of the
// renderer and of the production code: the order the brief fixes, because the
// ui renderer never pads the last column and a numeric column there would not
// line up.
var sandboxColumns = []string{"NAME", "STATE", "MEMORY", "VCPUS", "IMAGE", "IP"}

// assertSandboxTable holds a rendered table to the six-column set: every row has
// six cells, each column starts at the same offset on every line, and every
// column but the last ends where its padded width says.
//
// The widths are recomputed here from the cells themselves — max over the header
// and every cell of that column — so an assertion cannot be satisfied by a
// renderer and a test that moved together.
func assertSandboxTable(t *testing.T, out string) [][]string {
	t.Helper()
	lines := nonEmptyLines(out)
	if len(lines) == 0 {
		t.Fatalf("the table is empty; want a header and rows")
	}
	header := strings.Fields(lines[0])
	if strings.Join(header, " ") != strings.Join(sandboxColumns, " ") {
		t.Fatalf("the header is %q, want %q", header, sandboxColumns)
	}
	rows := make([][]string, 0, len(lines)-1)
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != len(sandboxColumns) {
			t.Fatalf("a table row has %d field(s) %q, want %d: %q",
				len(fields), fields, len(sandboxColumns), line)
		}
		rows = append(rows, fields)
	}
	all := append([][]string{header}, rows...)

	// The column offsets, recomputed: each column starts where the previous
	// column's padded width plus the two-space gutter puts it. The LAST column is
	// not padded by the renderer, so it is checked only for presence, and the loop
	// over lines below skips it.
	widths := make([]int, len(sandboxColumns))
	for c := range sandboxColumns {
		for _, row := range all {
			if len(row[c]) > widths[c] {
				widths[c] = len(row[c])
			}
		}
	}
	offsets := make([]int, len(sandboxColumns))
	at := 0
	for c := range sandboxColumns {
		offsets[c] = at
		at += widths[c] + 2
	}
	for _, line := range lines {
		fieldAt := 0
		for c := 0; c < len(sandboxColumns)-1; c++ {
			if fieldAt > len(line) {
				t.Errorf("the line ends before column %d: %q", c, line)
				break
			}
			got := fieldAt
			for got < len(line) && line[got] == ' ' {
				got++
			}
			want := offsets[c]
			// A Right column is right-aligned inside its width, so its first
			// non-space byte is at want + width - len(cell); a Left one is at want.
			// Either way the PADDED column must end at want+width and be followed
			// by the two-space gutter.
			end := want + widths[c]
			if end > len(line) {
				t.Errorf("column %d is cut short; its padded field should end at %d: %q",
					c, end, line)
				break
			}
			if strings.TrimSpace(line[got:end]) == "" {
				t.Errorf("column %d has no cell at %d..%d: %q", c, want, end, line)
				break
			}
			if next := line[end:]; !strings.HasPrefix(next, "  ") {
				t.Errorf("column %d's gutter is not the two-space gutter at %d: %q",
					c, end, line)
				break
			}
			fieldAt = end + 2
		}
	}
	return rows
}

// assertPageShape is the shared half of the two page claims: the options.Section order,
// and the OPTIONS column computed independently of the renderer.
func assertPageShape(t *testing.T, what, page string, order []string) {
	t.Helper()
	last := -1
	for _, header := range order {
		at := testhelp.SectionStart(page, header)
		if at < 0 {
			t.Fatalf("%s has no %s options.Section:\n%s", what, header, page)
		}
		if at <= last {
			t.Fatalf("%s's %s options.Section is out of order; want %s", what, header, order)
		}
		last = at
	}

	for _, header := range []string{"GLOBAL OPTIONS", "OPTIONS", "COMMANDS"} {
		if testhelp.SectionStart(page, header) < 0 {
			continue
		}
		body := testhelp.SectionBody(t, page, header)
		widest := 0
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "  ") || strings.HasPrefix(strings.TrimSpace(line), "default:") {
				continue
			}
			label := strings.TrimSpace(line)
			if at := testhelp.DescriptionColumn(line); at > 0 && at < len(line) {
				label = strings.TrimSpace(line[:at])
			}
			if len(label) > widest {
				widest = len(label)
			}
		}
		want := 2 + widest + 2
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "  ") || strings.HasPrefix(strings.TrimSpace(line), "default:") {
				continue
			}
			if at := testhelp.DescriptionColumn(line); at > 0 && at != want {
				t.Errorf("%s: a %s row starts its description at column %d, want %d "+
					"(2 + the widest label + 2), which is the shared renderer's layout: %q",
					what, header, at, want, line)
			}
		}
	}
}

// documentsFlag reports whether an OPTIONS block carries flag as a WHOLE token.
//
// A substring check would be wrong in the direction that matters: -image is a
// prefix of -image-map, so `strings.Contains(body, "-image")` claims a leak that
// is really a different flag. The token must be followed by a space or end the
// line, which is how the renderer lays a flag out.
func documentsFlag(body, flag string) bool {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == flag || strings.HasPrefix(trimmed, flag+" ") || strings.HasPrefix(trimmed, flag+"=") {
			return true
		}
	}
	return false
}

// splitExitRow parses one EXIT STATUS line into the codes it names and the
// sentence after them. Codes are "N", "N-M" or "N-255"; anything before the
// meaning that is not a code fails the parse.
func splitExitRow(line string) (codes []int, meaning string, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return nil, "", false
	}
	spec := fields[0]
	lo, hi, isRange := strings.Cut(spec, "-")
	start, err := strconv.Atoi(lo)
	if err != nil {
		return nil, "", false
	}
	end := start
	if isRange {
		if end, err = strconv.Atoi(hi); err != nil {
			return nil, "", false
		}
	}
	if end < start {
		return nil, "", false
	}
	for c := start; c <= end; c++ {
		codes = append(codes, c)
	}
	return codes, strings.Join(fields[1:], " "), true
}

// --- fixtures ------------------------------------------------------------

// seededSandbox builds one sandbox through the real create use case over the
// group's own Deps and repo, and returns both. The repo the verbs read is the
// one seeded here, which is what makes the workflow assertions one process.
func seededSandbox(t *testing.T) (*sandbox.Deps, *sandbox.Sandbox) {
	t.Helper()
	deps, repo := seededRepo(t, nil)
	return deps, createInRepo(t, deps, repo)
}

// createInRepo creates one sandbox with the real use case and stores it, which
// is what `sandbox create` does.
func createInRepo(t *testing.T, deps *sandbox.Deps, repo *sandbox.Repo) *sandbox.Sandbox {
	t.Helper()
	sb, err := sandbox.NewCreateSandbox(*deps).CreateSandbox(t.Context(), sandbox.CreateCommand{
		Image: "alpine:3.20", DNS: []string{"192.0.2.53"},
		GIDPolicy: kernel.DefaultUserGroupPolicy,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	repo.Put(sb)
	return sb
}

// seededRepo returns the group's Deps and repo, installing both as the values a
// verb invocation will read so the test and the CLIs agree on one process.
func seededRepo(t *testing.T, _ *sandbox.Sandbox) (*sandbox.Deps, *sandbox.Repo) {
	t.Helper()
	deps := scaffoldDeps(t)
	repo := sandbox.NewRepo()

	prevDeps, prevRepo := svdeps.GroupDeps, svdeps.GroupRepo
	svdeps.GroupDeps = func(*options.Options) (*sandbox.Deps, error) { return deps, nil }
	svdeps.GroupRepo = func() *sandbox.Repo { return repo }
	t.Cleanup(func() { svdeps.GroupDeps, svdeps.GroupRepo = prevDeps, prevRepo })

	return deps, repo
}

// scaffoldDeps is the Deps a verb resolves for -backend=fake, built through the
// same backend.Open switch runDaemon uses so a test cannot wire a different set.
// It passes -dns because the host's resolv.conf is not the guest's: a fixture
// that depended on it would pass on one host and refuse on another.
func scaffoldDeps(t *testing.T) *sandbox.Deps {
	t.Helper()
	fs := options.NewFlagSet()
	o := options.RegisterFlags(fs)
	if err := fs.Parse([]string{"-backend=" + options.BackendFake, "-dns=192.0.2.53"}); err != nil {
		t.Fatalf("parse fixture flags: %v", err)
	}
	deps, err := svdeps.Open(o)
	if err != nil {
		t.Fatalf("svdeps.Open(fake): %v", err)
	}
	return deps
}

// sandboxInvocationFor builds an invocation the way sandboxDispatch does for the
// same argv, WITHOUT the dispatch: the stream-ordering tests call the verb body
// directly so they can read the exit code and the run's error separately from the
// process exit.
func sandboxInvocationFor(t *testing.T, verb string, after []string) (*svinvoke.Invocation, error) {
	t.Helper()
	inv, err := svinvoke.New(verb, nil, after)
	if err != nil {
		return nil, err
	}
	if !inv.Help {
		inv.Stdout = io.Discard
		inv.Stderr = io.Discard
	}
	return inv, nil
}

// gatedStreamer returns one gatedStream per Start whose script runs in its own
// goroutine. Chunks are delivered on unbuffered channels, and the script waits
// for the test's gates between chunks, so delivery order is fixed by observed
// writes rather than by delays.
type gatedStreamer struct {
	script func(ctx context.Context, st *gatedStream)
}

func (g *gatedStreamer) Start(ctx context.Context, _ sandbox.Machine, _ cmdp.Command) (cmdp.ExecStream, error) {
	st := &gatedStream{
		stdout: make(chan []byte),
		stderr: make(chan []byte),
		done:   make(chan struct{}),
	}
	go func() {
		defer close(st.done)
		defer close(st.stdout)
		defer close(st.stderr)
		g.script(ctx, st)
	}()
	return st, nil
}

// gatedStream is one scripted cmdp.ExecStream. Wait reports the scripted exit
// code once the script has delivered its last chunk and closed both channels.
type gatedStream struct {
	stdout chan []byte
	stderr chan []byte
	done   chan struct{}
	exit   kernel.ExitCode
}

// send delivers one chunk, reporting false when the verb stopped reading or the
// hang guard fired.
func (s *gatedStream) send(ctx context.Context, ch chan<- []byte, data string) bool {
	select {
	case ch <- []byte(data):
		return true
	case <-ctx.Done():
		return false
	case <-time.After(hangGuard):
		return false
	}
}

func (s *gatedStream) Stdout() <-chan []byte { return s.stdout }
func (s *gatedStream) Stderr() <-chan []byte { return s.stderr }
func (s *gatedStream) ContainerID() string   { return "ctr-1" }
func (s *gatedStream) ExecID() string        { return "exec-1" }
func (s *gatedStream) Wait(ctx context.Context) (cmdp.ExecResult, error) {
	select {
	case <-s.done:
		return cmdp.ExecResult{ExitCode: s.exit}, nil
	case <-ctx.Done():
		return cmdp.ExecResult{}, ctx.Err()
	}
}
func (s *gatedStream) Close() error { return nil }

// stderrStreamer decorates a cmdp.ExecStreamer so the stream it returns also
// carries a fixed stderr transcript (the fake's stderr channel is empty by
// design).
type stderrStreamer struct {
	cmdp.ExecStreamer
	stderr [][]byte
}

func (s *stderrStreamer) Start(ctx context.Context, m sandbox.Machine, cmd cmdp.Command) (cmdp.ExecStream, error) {
	inner, err := s.ExecStreamer.Start(ctx, m, cmd)
	if err != nil {
		return nil, err
	}
	ch := make(chan []byte, len(s.stderr))
	for _, chunk := range s.stderr {
		ch <- chunk
	}
	close(ch)
	return &stderrOverride{ExecStream: inner, stderr: ch}, nil
}

// stderrOverride is one decorated ExecStream: the inner stdout, and the
// scripted stderr.
type stderrOverride struct {
	cmdp.ExecStream
	stderr <-chan []byte
}

func (s *stderrOverride) Stderr() <-chan []byte { return s.stderr }

// scriptableStreamer returns the fake backend's streamer reset to CHUNK mode.
//
// THE RESET MATTERS: the binary wires NewScriptedStreamer, which installs a
// SetScript queue (composition/wiring/wiring.go:212-230), and the fake prefers the script over the
// chunks (fake/stream.go:196-220). A test that only called SetChunks would still
// receive the script's "hello\n"/0 and would prove nothing about its own fixture.
// SetScript with an empty slice clears the queue, so the chunks and exit code the
// test sets are what the verb sees.
// scriptableStreamer returns the fake backend's scripted streamer AND installs
// it as the group's stream seam, so the verb's invocation reads the very object
// the test scripts. Without installing it, svinvoke.New would call the
// default seam and build a SECOND streamer carrying NewScriptedStreamer's
// default "hello\n" script, and the test's chunks would never be read.
func scriptableStreamer(t *testing.T, deps *sandbox.Deps) *fake.Streamer {
	t.Helper()
	s := svdeps.GroupStream(options.BackendFake, deps)
	streamer, ok := s.(*fake.Streamer)
	if !ok {
		t.Fatalf("the fake backend's Stream is %T, not the scripted double", s)
	}
	streamer.SetScript(nil)
	prev := svdeps.GroupStream
	svdeps.GroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer { return streamer }
	t.Cleanup(func() { svdeps.GroupStream = prev })
	return streamer
}

// nonEmptyLines is a rendered block's lines without the blank ones.
func nonEmptyLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// execExamplesCreateTheirOperand reports whether an example block contains a
// `aiboxd sandbox-dev create ...` line, which is what makes a following exec example
// runnable at all.
func execExamplesCreateTheirOperand(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if verb, _, ok := sandboxInvocationIn(line); ok && verb == "create" {
			return true
		}
	}
	return false
}

// sandboxInvocationIn reports the verb and the first operand of a
// `aiboxd sandbox-dev VERB OPERAND ...` line.
func sandboxInvocationIn(line string) (verb, operand string, ok bool) {
	fields := strings.Fields(line)
	for i := 0; i+2 < len(fields); i++ {
		if fields[i] == "sandbox-dev" && strings.HasPrefix(fields[i+1], "-") == false {
			verb = fields[i+1]
			next := fields[i+2]
			if !strings.HasPrefix(next, "-") {
				operand = next
			}
			return verb, operand, true
		}
	}
	return "", "", false
}

// runSandbox runs `sandbox-dev <args...>` in-process and returns its exit code and
// streams. The group is exercised through its own entry point because this
// package must not import the root dispatcher.
func runSandbox(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	// The group's own entry point takes the verb's argv; the leading "sandbox-dev" an
	// operator types is the root's word for the group, not the group's.
	if len(args) > 0 && args[0] == "sandbox-dev" {
		args = args[1:]
	}
	var out, errb strings.Builder
	code = root.Run(args, &out, &errb)
	if code == 0 && errb.Len() > 0 {
		t.Logf("sandbox %v stderr: %s", args, errb.String())
	}
	return code, out.String(), errb.String()
}
