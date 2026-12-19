package httpapi

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"aiboxd/internal/ports"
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
// from real components rather than padding: several long directory names and a
// long file name, all within Linux's NAME_MAX (255 bytes per component) and
// PATH_MAX (4096).
//
// The bound must hold for the LONGEST path, not for the one path that was
// observed during debugging, because the staging path embeds the entry path in
// hex (fsWriteChunkTmp), which DOUBLES its length inside the append command.
func fsWorstCasePath() string {
	segment := strings.Repeat("d", 200)
	name := strings.Repeat("f", 200)
	return "/vercel/sandbox/" + strings.Join([]string{segment, segment, segment, segment, segment}, "/") + "/" + name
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
// This builds the real plan through fileWriteCommands for a worst-case entry
// (worst-case PATH, every chunk full) and measures the LONGEST argument of every
// exec. Raising fsWritePayloadMax past what MAX_ARG_STRLEN allows reddens this
// immediately — that is the mutation it exists for.
func TestFsWriteAppendArgvFitsMaxArgStrLen(t *testing.T) {
	f := ports.GuestFile{
		Path:    fsWorstCasePath(),
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0xff}, fsWriteMaxEntry),
	}
	cmds, _, err := fileWriteCommands(f)
	if err != nil {
		t.Fatalf("fileWriteCommands: %v", err)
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
					"ttrpc frame: fsWritePayloadMax is %d",
					i, len(cmds), len(arg), len(arg)+1, maxArgStrLen, fsWritePayloadMax)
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
// an extra exec on a 683-exec file.
//
// It measures the real append command rather than recomputing the constant's
// formula, so it fails if the derivation in the handler drifts from the command
// the handler actually builds.
func TestFsWriteChunkBoundIsSetByMaxArgStrLen(t *testing.T) {
	const maxArgStrLen = 32 * 4096

	// The largest possible append argument, from a path at the route's limit.
	cmds, _, err := fileWriteCommands(ports.GuestFile{
		Path:    fsWorstCasePath(),
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0xff}, fsWritePayloadMax+1),
	})
	if err != nil {
		t.Fatalf("fileWriteCommands: %v", err)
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
			"for no reason (fsWritePayloadMax = %d)",
			biggest, min, float64(biggest)/1024, float64(maxArgStrLen)/1024, fsWritePayloadMax)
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
	if fsWritePayloadMax >= maxArgStrLen {
		t.Fatalf("fsWritePayloadMax = %d is not below MAX_ARG_STRLEN = %d: a chunk's base64 pays "+
			"4/3, so a payload at this bound cannot fit one argv element", fsWritePayloadMax, maxArgStrLen)
	}
	if fsWritePayloadMax >= ttrpcMessageMax {
		t.Fatalf("fsWritePayloadMax = %d is not below the ttrpc frame cap %d",
			fsWritePayloadMax, ttrpcMessageMax)
	}
	if fsWritePayloadMax >= argMax {
		t.Fatalf("fsWritePayloadMax = %d is not below ARG_MAX = %d", fsWritePayloadMax, argMax)
	}
	// The base64 of a full chunk, plus the wrapper, must fit ONE string. This is
	// the arithmetic MAX_ARG_STRLEN forces: content = floor((limit - overhead)/4)*3.
	encoded := (fsWritePayloadMax + 2) / 3 * 4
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
