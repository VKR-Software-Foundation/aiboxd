package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// TestSandboxListIsATable is S4's structural claim: the human `list` output is the
// six-column ui table, and the columns line up because the renderer padded
// them, not because the values happened to be the same width.
//
// Two sandboxes with DIFFERENT image lengths make the IMAGE column the widest
// cell in one row and not the other, so a single-space join would move IP.
//
// MUTATION: join the cells with single spaces -> IP's offset moves with the image
// length and the recomputed offsets red. Drop VCPUS from the headers -> the
// header token count reds (and every row is one cell short, which the renderer
// refuses by panicking). Put MEMORY or VCPUS last -> the last column is never
// padded, so that column's offset arithmetic fails for a row whose value is
// narrower than the header.
func TestSandboxListIsATable(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	for _, image := range []string{"alpine:3.20", "debian:bookworm-with-a-deliberately-long-name"} {
		sb, err := sandbox.NewCreateSandbox(*deps).CreateSandbox(t.Context(), sandbox.CreateCommand{
			Image: image, DNS: []string{"192.0.2.53"},
			GIDPolicy: kernel.DefaultUserGroupPolicy,
		})
		if err != nil {
			t.Fatalf("create %s: %v", image, err)
		}
		repo.Put(sb)
	}

	code, out, stderr := runSandbox(t, "sandbox-dev", "list")
	if code != options.ExitOK {
		t.Fatalf("list exited %d (stderr %q)", code, stderr)
	}
	rows := assertSandboxTable(t, out)
	if len(rows) != 2 {
		t.Fatalf("list rendered %d row(s), want 2:\n%s", len(rows), out)
	}
	for _, row := range rows {
		if row[1] != "ready" {
			t.Errorf("the STATE cell is %q, want ready: %q", row[1], row)
		}
		if row[3] != "1" {
			t.Errorf("the VCPUS cell is %q, want the sandbox's 1 vCPU: %q", row[3], row)
		}
	}
}

// TestSandboxListQuietPrintsIDsOnly is S4's -q half: a script asks for the ids, so
// it gets one id per line and no table — no header, no padding, no trailing spaces.
//
// The two ids are the ones the domain MINTED, read back from repo.IDs() (which is
// sorted), so the expectation is independent of the id generator's values.
//
// MUTATION: print the table regardless of -q -> red, because the output is no
// longer exactly the two ids. Pad the ids to the table's column width -> red on
// the exact string.
func TestSandboxListQuietPrintsIDsOnly(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	for range []int{0, 1} {
		createInRepo(t, deps, repo)
	}
	ids := repo.IDs()
	if len(ids) != 2 {
		t.Fatalf("the fixture stored %d sandbox(es), want 2", len(ids))
	}

	code, out, stderr := runSandbox(t, "sandbox-dev", "list", "-q")
	if code != options.ExitOK {
		t.Fatalf("list -q exited %d (stderr %q)", code, stderr)
	}
	want := ids[0] + "\n" + ids[1] + "\n"
	if out != want {
		t.Errorf("list -q printed %q, want exactly %q", out, want)
	}
	if stderr != "" {
		t.Errorf("list -q wrote to stderr: %q", stderr)
	}
}

// TestSandboxListQuietOnAnEmptyRepoPrintsNothing is the empty half: -q on nothing
// is empty stdout, exit 0, and no header. A script that wanted ids gets an empty
// input, which is what "no sandboxes" means to a script.
//
// MUTATION: print the header when the repo is empty -> red. Print the
// process-lifetime sentence to stdout instead of stderr -> red.
func TestSandboxListQuietOnAnEmptyRepoPrintsNothing(t *testing.T) {
	seededRepo(t, nil)
	code, out, stderr := runSandbox(t, "sandbox-dev", "list", "-q")
	if code != options.ExitOK {
		t.Fatalf("list -q on an empty repo exited %d (stderr %q)", code, stderr)
	}
	if out != "" {
		t.Errorf("list -q on an empty repo printed to stdout: %q", out)
	}
	if strings.TrimSpace(stderr) == "" {
		t.Error("list -q on an empty repo said nothing on stderr; the empty repo is a fact " +
			"the human half reports")
	}
}

// TestSandboxListOnAnEmptyRepoPrintsNoTable is S4's empty case for the human
// half: exit 0, empty stdout, and the sentence on STDERR rather than a bare header
// that reads as "nothing exists, but here are columns".
//
// MUTATION: print the header when empty -> red on stdout. Keep the old sentence
// that asserts a process-lifetime fact in the wrong shape -> red on the wording
// assertion below, which pins the words a reader depends on.
func TestSandboxListOnAnEmptyRepoPrintsNoTable(t *testing.T) {
	seededRepo(t, nil)
	code, out, stderr := runSandbox(t, "sandbox-dev", "list")
	if code != options.ExitOK {
		t.Fatalf("list on an empty repo exited %d, want %d", code, options.ExitOK)
	}
	if out != "" {
		t.Errorf("list on an empty repo printed to stdout: %q", out)
	}
	if !strings.Contains(stderr, "this process") {
		t.Errorf("the empty-list sentence does not say the repo is this process's: %q", stderr)
	}
	for _, column := range sandboxColumns {
		if strings.Contains(stderr, column) {
			t.Errorf("the empty-list sentence reads as a table header (it names %q): %q",
				column, stderr)
		}
	}
}

// TestSandboxGetPrintsExactlyOneRow is S4's get half: one row, one header, so the
// single row is readable on its own and the shape matches `list`.
//
// MUTATION: print the header twice on get -> red on the row count. Print no header
// -> red, because the row is then unattributed. Print two rows -> red.
func TestSandboxGetPrintsExactlyOneRow(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)

	code, out, stderr := runSandbox(t, "sandbox-dev", "get", sb.ID())
	if code != options.ExitOK {
		t.Fatalf("get exited %d (stderr %q)", code, stderr)
	}
	lines := nonEmptyLines(out)
	if len(lines) != 2 {
		t.Fatalf("get printed %d line(s), want a header and exactly one row:\n%s", len(lines), out)
	}
	rows := assertSandboxTable(t, out)
	if len(rows) != 1 {
		t.Fatalf("get rendered %d row(s), want 1:\n%s", len(rows), out)
	}
	if rows[0][0] != sb.ID() {
		t.Errorf("get's row names %q, want %q", rows[0][0], sb.ID())
	}
}

// TestSandboxGetQuietPrintsTheIDAlone is get's -q: the bare id, nothing else, so a
// script can capture it.
//
// MUTATION: print the table under -q -> red. Print the id with a label -> red.
func TestSandboxGetQuietPrintsTheIDAlone(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)

	code, out, stderr := runSandbox(t, "sandbox-dev", "get", sb.ID(), "-q")
	if code != options.ExitOK {
		t.Fatalf("get -q exited %d (stderr %q)", code, stderr)
	}
	if out != sb.ID()+"\n" {
		t.Errorf("get -q printed %q, want %q", out, sb.ID()+"\n")
	}
}

// --- 5. -json reports the facts the human output shows --------------------

// TestSandboxListAndGetReportTheSameFactsAsJSON is requirement 5: the -json
// output parses, and every field the human columns show is in it. This is the
// programmatic half — a script reads the JSON, a person reads the table, and the
// two cannot describe different sandboxes.
//
// MUTATION: drop `ip` from the record -> the human IP column loses it AND this
// decode leaves it "" -> red. Print the JSON with a different key -> red,
// because the decode finds no `image`. Return a JSON OBJECT from `list` (not an
// array) -> red at Unmarshal.
func TestSandboxListAndGetReportTheSameFactsAsJSON(t *testing.T) {
	_, sb := seededSandbox(t)

	code, human, stderr := runSandbox(t, "sandbox-dev", "list")
	if code != options.ExitOK {
		t.Fatalf("list exited %d (stderr %q)", code, stderr)
	}
	code, jsonOut, stderr := runSandbox(t, "sandbox-dev", "list", "-json")
	if code != options.ExitOK {
		t.Fatalf("list -json exited %d (stderr %q)", code, stderr)
	}
	recs := decodeRecords(t, jsonOut)
	if len(recs) != 1 {
		t.Fatalf("list -json holds %d record(s), want 1:\n%s", len(recs), jsonOut)
	}
	want := jsonRecord{
		ID:     sb.ID(),
		State:  sb.State().String(),
		Image:  sb.Image().String(),
		IP:     sb.Attachment().IP(),
		Memory: int(sb.MemoryMiB()),
		VCPUs:  int(sb.VCPUs()),
	}
	if recs[0] != want {
		t.Errorf("list -json = %+v, want %+v", recs[0], want)
	}
	// Every fact in the JSON is in the human row: the columns are not a second,
	// smaller set of facts.
	for _, fact := range []string{want.ID, want.State, want.Image, want.IP} {
		if !strings.Contains(human, fact) {
			t.Errorf("the human `list` output does not show %q:\n%s", fact, human)
		}
	}
	// And the two agree about the SAME sandbox.
	code, getJSON, stderr := runSandbox(t, "sandbox-dev", "get", sb.ID(), "-json")
	if code != options.ExitOK {
		t.Fatalf("get -json exited %d (stderr %q)", code, stderr)
	}
	if got := decodeRecord(t, getJSON); got != want {
		t.Errorf("get -json = %+v, want the record list printed: %+v", got, want)
	}

	// A `get` for a name that does not exist is a FAILURE naming it, not an
	// empty record: silently printing an empty object would look like a sandbox
	// with no fields.
	code, _, stderr = runSandbox(t, "sandbox-dev", "get", "sb-does-not-exist", "-json")
	if code != options.ExitFail {
		t.Errorf("get of a missing sandbox exited %d, want %d", code, options.ExitFail)
	}
	if !strings.Contains(stderr, "sb-does-not-exist") {
		t.Errorf("the refusal does not name the missing sandbox: %q", stderr)
	}
}
