package tests

import (
	"bytes"
	"encoding/base64"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"

	"aiboxd/internal/domain/guestfs"
)

// The per-chunk bound was set from the LARGEST transport limit and ignored the
// SMALLEST one, which is the one that actually kills the route.
//
// Confirmed live: an 8 MiB fs.writeFile returned
//
//	409 guest_command_failed … exit 7: no output
//
// while a 5-byte write and a 5-byte binary write in the same sandbox succeeded.
// Exit 7 is the guest agent's own "exec failed" answer: execve(2) refused the
// argv BEFORE the command ran, with E2BIG, because a single argv element exceeded
// MAX_ARG_STRLEN. The old tests only asserted the ttrpc frame (≤ 4 MiB), so every
// one of them stayed green while every file over one real chunk was dead.
//
// These tests measure the BUILT argv, not a re-derived formula. A test that
// restates the arithmetic passes when both copies are wrong; only measuring the
// real command catches that.

// fsWorstCasePath is the longest legal guest path this route can address, made
// from real components rather than padding: directory names of at most NAME_MAX
// (255 bytes per component) filled up to PATH_MAX-1 bytes (4095; PATH_MAX is 4096
// including the terminating NUL).
//
// The bound must hold for the LONGEST path, not for the one path that was
// observed during debugging.
func fsWorstCasePath() string {
	const maxPath = 4095 // PATH_MAX (4096) includes the terminating NUL
	var b strings.Builder
	b.WriteString("/vercel/sandbox")
	for b.Len() < maxPath {
		remaining := maxPath - b.Len()
		if remaining <= 256 {
			b.WriteByte('/')
			b.WriteString(strings.Repeat("f", remaining-1))
			break
		}
		b.WriteByte('/')
		b.WriteString(strings.Repeat("d", 255))
	}
	return b.String()
}

// TestFsWriteAppendArgvFitsMaxArgStrLen is THE guard the previous tests lacked.
//
// Linux caps ONE argv/environment string at 32 pages:
//
//	include/uapi/linux/binfmts.h:  #define MAX_ARG_STRLEN (PAGE_SIZE * 32)
//
// with PAGE_SIZE 4096 on both x86_64 and arm64, i.e. 131,072 bytes — measured on
// this host: an argument of 131,072 bytes fails execve with E2BIG, 110,000
// succeeds. Each chunk is delivered as ONE single-quoted argv element, so that
// cap, and nothing else, bounds what one chunk may carry.
//
// This builds the real plan through guestfs.FileWriteCommands for a worst-case
// entry (worst-case PATH, every chunk full) and measures the LONGEST argument of
// every exec. Raising guestfs.PayloadMax past what MAX_ARG_STRLEN allows reddens
// this immediately — that is the mutation it exists for.
func TestFsWriteAppendArgvFitsMaxArgStrLen(t *testing.T) {
	f := guestfs.GuestFile{
		Path:    fsWorstCasePath(),
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0xff}, guestfs.MaxEntry),
	}
	cmds, _, err := guestfs.FileWriteCommands(f)
	if err != nil {
		t.Fatalf("guestfs.FileWriteCommands: %v", err)
	}

	// MAX_ARG_STRLEN is the limit on the string INCLUDING its terminating NUL,
	// which execve counts, so the usable content is one byte less. Measure
	// against the limit itself: an arg is legal only while len(arg)+1 <= limit.
	const maxArgStrLen = 32 * 4096 // PAGE_SIZE * 32, PAGE_SIZE = 4096

	longest := 0
	longestAt := -1
	for i, cmd := range cmds {
		for _, arg := range cmd.Args {
			if len(arg) > longest {
				longest, longestAt = len(arg), i
			}
			if len(arg)+1 > maxArgStrLen {
				t.Fatalf("exec %d of %d passes a %d-byte argv element, which with its NUL is %d "+
					"bytes: over MAX_ARG_STRLEN = %d (PAGE_SIZE*32). The guest's execve would "+
					"return E2BIG and the command would never run — this is the exit-7 failure. "+
					"The per-chunk bound must be derived from MAX_ARG_STRLEN, not from the 4 MiB "+
					"ttrpc frame: guestfs.PayloadMax is %d",
					i, len(cmds), len(arg), len(arg)+1, maxArgStrLen, guestfs.PayloadMax)
			}
		}
	}
	if longestAt < 0 {
		t.Fatal("the plan has no arguments at all")
	}
	t.Logf("worst case: %d execs, longest argv element %d bytes (%.1f KiB), limit %d",
		len(cmds), longest, float64(longest)/1024, maxArgStrLen)
}

// TestFsWriteChunkBoundIsSetByMaxArgStrLen pins that the payload bound is BELOW
// what one argv element can carry, with the wrapper and the staging path paid
// for — and that it is not arbitrarily smaller, because every byte of slack is
// an extra exec on a 687-exec file.
//
// It measures the real append command rather than recomputing the constant's
// formula, so it fails if the derivation in the slice drifts from the command it
// actually builds.
func TestFsWriteChunkBoundIsSetByMaxArgStrLen(t *testing.T) {
	const maxArgStrLen = 32 * 4096

	// The largest possible append argument, from a path at the route's limit.
	cmds, _, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    fsWorstCasePath(),
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0xff}, guestfs.PayloadMax+1),
	})
	if err != nil {
		t.Fatalf("guestfs.FileWriteCommands: %v", err)
	}
	var biggest int
	for _, cmd := range cmds {
		for _, arg := range cmd.Args {
			// Only the append statements carry content; the open and install do
			// not, and comparing them would pin nothing.
			if strings.HasPrefix(arg, "printf %s ") && len(arg) > biggest {
				biggest = len(arg)
			}
		}
	}
	if biggest == 0 {
		t.Fatal("no append statement was built")
	}
	if biggest+1 > maxArgStrLen {
		t.Fatalf("a full chunk's append argument is %d bytes (+NUL = %d), over MAX_ARG_STRLEN %d",
			biggest, biggest+1, maxArgStrLen)
	}
	// The bound must not be wastefully below the limit: at least 60% of the
	// usable argv string, or the chunk count is inflated for no transport reason.
	if min := maxArgStrLen * 6 / 10; biggest < min {
		t.Fatalf("a full chunk's append argument is only %d bytes, under %d: %.2f KiB of the "+
			"%.2f KiB MAX_ARG_STRLEN budget is unused, so every chunk pays extra exec round trips "+
			"for no reason (guestfs.PayloadMax = %d)",
			biggest, min, float64(biggest)/1024, float64(maxArgStrLen)/1024, guestfs.PayloadMax)
	}
}

// TestFsWritePayloadMaxAccountsForEveryLimit documents all three limits in one
// place, so a future reader sees why the smallest wins.
//
//	ttrpc  messageLengthMax  4 MiB    the FRAME, and the only one the old tests checked
//	Linux  ARG_MAX               2 MiB  whole argv+envp block: not binding here
//	Linux  MAX_ARG_STRLEN    131,072 B  ONE string: binding, and 31.3× below the old bound
func TestFsWritePayloadMaxAccountsForEveryLimit(t *testing.T) {
	const (
		ttrpcMessageMax = 4 << 20
		argMax          = 2 << 20
		maxArgStrLen    = 32 * 4096
	)
	if guestfs.PayloadMax >= maxArgStrLen {
		t.Fatalf("guestfs.PayloadMax = %d is not below MAX_ARG_STRLEN = %d: a chunk's base64 pays "+
			"4/3, so a payload at this bound cannot fit one argv element", guestfs.PayloadMax, maxArgStrLen)
	}
	if guestfs.PayloadMax >= ttrpcMessageMax {
		t.Fatalf("guestfs.PayloadMax = %d is not below the ttrpc frame cap %d",
			guestfs.PayloadMax, ttrpcMessageMax)
	}
	if guestfs.PayloadMax >= argMax {
		t.Fatalf("guestfs.PayloadMax = %d is not below ARG_MAX = %d", guestfs.PayloadMax, argMax)
	}
	// The base64 of a full chunk, plus the wrapper, must fit ONE string. This is
	// the arithmetic MAX_ARG_STRLEN forces: content = floor((limit - overhead)/4)*3.
	encoded := (guestfs.PayloadMax + 2) / 3 * 4
	if encoded >= maxArgStrLen {
		t.Fatalf("base64 of a full chunk is %d bytes, already over MAX_ARG_STRLEN %d before the "+
			"`printf %%s '' | base64 -d >> ...` wrapper is added", encoded, maxArgStrLen)
	}
}

// TestFsWriteArgvBudgetHoldsOnThisHost measures the kernel's real answer rather
// than trusting the constant: an argv element at MAX_ARG_STRLEN must fail
// execve and one well under it must succeed.
//
// It is skipped where the probe cannot run (no /bin/sh), so it never becomes a
// flaky gate — but where it runs, it proves the number the bound is derived from.
func TestFsWriteArgvBudgetHoldsOnThisHost(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is not available to probe execve")
	}
	const maxArgStrLen = 32 * 4096

	probe := func(n int) error {
		cmd := exec.Command("/bin/sh", "-c", "true", strings.Repeat("x", n))
		return cmd.Run()
	}
	if err := probe(110_000); err != nil {
		t.Fatalf("a 110000-byte argv element was refused (%v): the host's limit is LOWER than "+
			"MAX_ARG_STRLEN = %d, so the bound derived from it is not conservative", err, maxArgStrLen)
	}
	if err := probe(maxArgStrLen); err == nil {
		t.Fatalf("a %d-byte argv element was ACCEPTED: if the limit is higher, the bound is "+
			"merely conservative rather than wrong — but if lower, it is the E2BIG defect",
			maxArgStrLen)
	}
}

// TestFsWritePayloadChunksCoverOneEntry is the RELATIONSHIP PIN.
//
// Two constants decide what this route accepts, and they contradicted each
// other once already: guestfs.MaxEntry (the per-allocation / decompression bound,
// 64 MiB) and guestfs.PayloadMax (what one argv element can carry, ~96 KiB,
// bounded by MAX_ARG_STRLEN rather than by the 4 MiB ttrpc frame).
// They cannot be equal — the transport does not move 64 MiB — so the contract
// is that the second DIVIDES the first, and that the chunk count is what bridges
// them:
//
//	chunks = ceil(guestfs.MaxEntry / guestfs.PayloadMax)
//
// A future edit that lowers guestfs.MaxEntry below one payload (its chunking path
// becomes dead code), or shifts either constant so the chunk count no longer
// covers or no longer minimally covers the entry bound, reddens THIS test.
//
// One edit is caught elsewhere, on purpose: raising guestfs.MaxEntry alone is
// still arithmetically consistent here, but it also raises the decompression
// bound, which the 256 MiB total and the bomb test refuse —
// TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum tries to deliver an entry
// of exactly guestfs.MaxEntry bytes and gets the typed 400 from the total bound.
// The two tests together are the pin; neither alone is.
func TestFsWritePayloadChunksCoverOneEntry(t *testing.T) {
	if guestfs.PayloadMax <= 0 {
		t.Fatalf("guestfs.PayloadMax = %d, want a positive per-message payload bound", guestfs.PayloadMax)
	}
	if guestfs.MaxEntry <= guestfs.PayloadMax {
		t.Fatalf("guestfs.MaxEntry = %d and guestfs.PayloadMax = %d: the entry bound must cover a "+
			"multi-chunk file, otherwise the chunked path above one payload is dead code and the "+
			"route silently accepts less than it claims", guestfs.MaxEntry, guestfs.PayloadMax)
	}

	chunks := guestfs.ChunkCount(guestfs.MaxEntry)
	if got, want := chunks*guestfs.PayloadMax, guestfs.MaxEntry; got < want {
		t.Fatalf("guestfs.ChunkCount(guestfs.MaxEntry) = %d chunks of %d bytes = %d bytes total, which "+
			"does not COVER guestfs.MaxEntry = %d: an entry of exactly the admitted maximum would be "+
			"refused by the delivery bound", chunks, guestfs.PayloadMax, got, want)
	}
	// One chunk fewer must NOT cover it, or the count is not the minimum and the
	// relationship is merely "bigger than needed" rather than pinned.
	if got := (chunks - 1) * guestfs.PayloadMax; got >= guestfs.MaxEntry {
		t.Fatalf("%d chunks of %d bytes = %d already covers guestfs.MaxEntry = %d, so "+
			"guestfs.ChunkCount returned more chunks than the entry needs",
			chunks-1, guestfs.PayloadMax, got, guestfs.MaxEntry)
	}
}

// TestFsWriteOnlyTheLastExecCanCreateTheTarget is the structural half of the
// safety claim above: it needs no fault injection, so it cannot be satisfied by
// a test that merely fails at the wrong moment.
//
// In the plan for a multi-chunk file, the target path may appear ONLY in the
// final exec. A chunk that names the target (appending partial bytes to it), or
// an install placed before the last chunk (renaming a short file onto it),
// reddens this immediately — and both are exactly the ways a chunked write can
// put a partial file where the caller will read it.
func TestFsWriteOnlyTheLastExecCanCreateTheTarget(t *testing.T) {
	const target = "/vercel/sandbox/multi.bin"
	cmds, staging, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    target,
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0x42}, 3*guestfs.PayloadMax+5),
	})
	if err != nil {
		t.Fatalf("guestfs.FileWriteCommands: %v", err)
	}
	if len(cmds) < 4 {
		t.Fatalf("a %d-byte file produced %d execs; want an open, several chunks and an install",
			3*guestfs.PayloadMax+5, len(cmds))
	}
	for i, cmd := range cmds {
		last := i == len(cmds)-1
		for _, arg := range cmd.Args {
			// The staging path is hex-encoded, so the plain target path can only
			// appear where a command addresses the target itself.
			if strings.Contains(arg, target) && !last {
				// The arg may be a multi-megabyte payload; quote only enough to
				// see where the target appeared.
				t.Fatalf("exec %d of %d names the target %q before the final rename: %.120q",
					i, len(cmds), target, arg)
			}
		}
	}
	if !strings.Contains(strings.Join(cmds[len(cmds)-1].Args, " "), "mv -f -- ") {
		t.Fatalf("the last exec is not the rename that installs the file: %v", cmds[len(cmds)-1].Args)
	}
	if dir := path.Dir(staging); dir != "/tmp" {
		t.Fatalf("staging path %q is not in %q", staging, "/tmp")
	}
}

// TestFsWriteChunkURLIsCollisionFree pins the staging path.
//
// The staging name is derived from the ENTRY, not from /tmp/<base> alone: two
// archives writing the same basename concurrently would otherwise interleave
// their chunks into one staging file, and the rename would install the mix.
func TestFsWriteChunkURLIsCollisionFree(t *testing.T) {
	entry := "/tmp"
	other := "/other/tmp"
	if guestfs.ChunkTmp(entry) == guestfs.ChunkTmp(other) {
		t.Fatalf("staging path for %q and %q is the same (%q): two concurrent writes of the same "+
			"basename would interleave their chunks", entry, other, guestfs.ChunkTmp(entry))
	}
	if dir := path.Dir(guestfs.ChunkTmp(entry)); dir != "/tmp" {
		t.Fatalf("the staging file lives in %q, want /tmp: it must be on the container's own "+
			"filesystem so the final rename is not an EXDEV", dir)
	}
	// The staging name must not be the entry's own path: that would install
	// chunks straight onto the target.
	if guestfs.ChunkTmp(entry) == entry {
		t.Fatalf("staging path %q IS the entry path: chunks would land at the target", entry)
	}
}

// TestFsWriteHostTmpIsNotUsed is a guard on the TEST fixtures, not on the
// slice: the staging path is a GUEST path and nothing in this package may open
// it on the host.
func TestFsWriteHostTmpIsNotUsed(t *testing.T) {
	p := guestfs.ChunkTmp("/vercel/sandbox/a.txt")
	if _, err := os.Stat(p); err == nil {
		t.Fatalf("%s exists on the HOST: the staging path is being written locally", p)
	}
	if !strings.HasPrefix(p, "/tmp/") {
		t.Fatalf("staging path %q is not under %q", p, "/tmp")
	}
}

// TestFsWriteAYearOfChunksStaysBounded is the 64 MiB command-list test.
//
// guestfs.MaxEntry stays 64 MiB, and the corrected per-chunk bound makes that
// ~687 execs instead of ~21. That is the accepted cost of a route that works, and
// this pins the arithmetic so it cannot silently become 6870: a chunk count that
// is off by a factor of ten is a tenfold increase in guest round trips for every
// large write.
//
// It asserts FINITE and CORRECT — the plan builds, every exec after the open and
// before the install is an append, and the total covered is the entry — without
// adding a memory path: the content is materialised once, exactly as the
// decompression bounds already allow, and the commands hold base64 ENCODINGS of
// slices of it rather than fresh copies of anything new.
func TestFsWriteAYearOfChunksStaysBounded(t *testing.T) {
	content := bytes.Repeat([]byte{0x5a}, guestfs.MaxEntry)
	cmds, staging, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    "/vercel/sandbox/huge.bin",
		Mode:    0o644,
		Content: content,
	})
	if err != nil {
		t.Fatalf("guestfs.FileWriteCommands at guestfs.MaxEntry: %v", err)
	}

	wantChunks := (guestfs.MaxEntry + guestfs.PayloadMax - 1) / guestfs.PayloadMax
	if got := len(cmds); got != wantChunks+2 {
		t.Fatalf("the plan for a %d-byte entry is %d execs, want %d chunks + open + install = %d",
			guestfs.MaxEntry, got, wantChunks, wantChunks+2)
	}
	if wantChunks < 500 {
		t.Fatalf("a %d-byte entry needs only %d chunks at guestfs.PayloadMax = %d: the bound is "+
			"still sized by something other than MAX_ARG_STRLEN",
			guestfs.MaxEntry, wantChunks, guestfs.PayloadMax)
	}
	if !strings.HasPrefix(staging, "/tmp/") {
		t.Fatalf("staging path %q is not in %q", staging, "/tmp")
	}

	// Every chunk must decode, and the decoded lengths must sum to the content,
	// so no chunk is lost, duplicated or truncated.
	var total int
	for i, cmd := range cmds[1 : len(cmds)-1] {
		script := cmd.Args[1]
		const start, pipe = "printf %s ", " | base64 -d >> "
		if len(script) < len(start)+len(pipe) || script[:len(start)] != start {
			t.Fatalf("exec %d is not an append: %.60q", i+1, script)
		}
		word, rest, ok := cutSingleQuoted(script[len(start):])
		if !ok || len(rest) < len(pipe) || rest[:len(pipe)] != pipe {
			t.Fatalf("exec %d does not end in %q: %.60q", i+1, pipe, script)
		}
		decoded, err := base64.StdEncoding.DecodeString(word)
		if err != nil {
			t.Fatalf("exec %d carries invalid base64: %v", i+1, err)
		}
		if len(decoded) > guestfs.PayloadMax {
			t.Fatalf("exec %d decodes to %d bytes, over guestfs.PayloadMax = %d",
				i+1, len(decoded), guestfs.PayloadMax)
		}
		total += len(decoded)
	}
	if total != guestfs.MaxEntry {
		t.Fatalf("the chunks decode to %d bytes total, want %d", total, guestfs.MaxEntry)
	}
}

// cutSingleQuoted reads ONE single-quoted shell word from the front of s and
// returns it with the remainder. It undoes guestfs.ShellQuote's escaped-quote
// form, where a literal `'` inside the word is written `'\”` — close, escaped
// quote, reopen — so a naive scan for the next `'` would end the word early.
func cutSingleQuoted(s string) (word, rest string, ok bool) {
	if !strings.HasPrefix(s, "'") {
		return "", "", false
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if strings.HasPrefix(s[i:], `'\''`) {
			b.WriteByte('\'')
			i += len(`'\''`) - 1
			continue
		}
		if s[i] == '\'' {
			return b.String(), s[i+1:], true
		}
		b.WriteByte(s[i])
	}
	return "", "", false
}
