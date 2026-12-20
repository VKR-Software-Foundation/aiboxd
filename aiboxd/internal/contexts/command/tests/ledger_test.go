package tests

import (
	"errors"
	"net/http"
	"testing"

	"aiboxd/internal/contexts/command"
)

// The ledger decision table, row by row, from the wire contract.
//
// EVERY row names the SDK line it comes from, because this is the one place a
// "reasonable" invention would look plausible and be wrong: the previous test in
// the tree that asserted its own prefix instead of the protocol's stayed green
// while the route was dead on a real guest.
//
// The request body is api-client/api-client.js:451-462:
//
//	const body = {
//	  data: params.data?.length ? Buffer.from(params.data).toString("base64") : undefined,
//	  offset: params.offset,
//	  close: params.close || undefined,
//	};
//
// and the response is CommandStdinResponse{command, bytesWritten}
// (api-client.js:47-54), where bytesWritten is the RUNNING TOTAL: command.js:317
// assigns it to stdinOffset and command.js:358 uses it for the offset probe.
func TestStdinLedgerPlanTable(t *testing.T) {
	// off is a helper for "the field was sent". nil means the key was absent,
	// which the SDK produces whenever it has no offset yet
	// (api-client.js:461: undefined keys are dropped by JSON.stringify).
	off := func(n int) *int { return &n }

	cases := []struct {
		name string
		// state
		accepted int
		closed   bool
		poisoned bool
		// request
		offset *int
		data   []byte
		close  bool
		// decision
		wantSend     bool
		wantData     string
		wantClose    bool
		wantStatus   int // 0 means "no error": the plan is a success path
		wantSentinel error
	}{
		// --- writes ---------------------------------------------------------
		{
			name: "fresh write, no offset",
			// command.js:314 sends `offset: this.stdinOffset ?? 0` but the
			// PROBE (command.js:350-358) sends none, and JSON drops undefined
			// keys — so absent must behave as 0, not as "unknown".
			data: []byte("abc"), wantSend: true, wantData: "abc",
		},
		{
			name:   "fresh write, offset 0",
			offset: off(0), data: []byte("abc"), wantSend: true, wantData: "abc",
		},
		{
			name: "write at the accepted offset",
			// The normal second write: command.js:317 set stdinOffset to the
			// previous bytesWritten, so the next request carries exactly it.
			accepted: 3, offset: off(3), data: []byte("abc"),
			wantSend: true, wantData: "abc",
		},
		{
			name: "exact resend issues no guest call",
			// The retry the SDK documents at api-client.js:445-450: "With
			// `offset`, the request is safe to resend (the server skips bytes it
			// already has)". Sending them again would duplicate a line in the
			// guest's stdin.
			accepted: 3, offset: off(0), data: []byte("abc"),
			wantSend: false, wantData: "",
		},
		{
			name: "partial resend sends only the suffix",
			// o < accepted < o+len(Y): skip was already delivered.
			accepted: 2, offset: off(0), data: []byte("abcde"),
			wantSend: true, wantData: "cde",
		},
		{
			name: "resend overlapping the boundary",
			// o=1, accepted=4. The buffer's first byte lands at stream position
			// 1 and the pipe already holds through position 4, so (accepted-o)
			// = 3 of these bytes are duplicates and the new suffix is data[3:]
			// = "de".
			accepted: 4, offset: off(1), data: []byte("abcde"),
			wantSend: true, wantData: "de",
		},
		{
			name: "gap is refused",
			// o > accepted: the client claims a position this server never
			// reached, so the bytes between are unaccounted for. Answering 200
			// would tell the client to continue from a lie.
			accepted: 3, offset: off(5), data: []byte("abc"),
			wantStatus: http.StatusBadRequest, wantSentinel: command.ErrBadStdinOffset,
		},
		{
			name: "negative offset is refused",
			// Not a position in a byte stream. Clamping it to 0 would silently
			// resend from the start.
			accepted: 3, offset: off(-1), data: []byte("abc"),
			wantStatus: http.StatusBadRequest, wantSentinel: command.ErrBadStdinOffset,
		},

		// --- probe ----------------------------------------------------------
		{
			name: "probe on a fresh command",
			// command.js:350-358: no data, no offset, no close. The SDK throws
			// "The API did not report the bytes written to stdin." without
			// bytesWritten (command.js:357), so this MUST be a 200 with a total.
			wantSend: false, wantData: "",
		},
		{
			name:     "probe after writes",
			accepted: 7, wantSend: false, wantData: "",
		},
		{
			name: "probe on a closed pipe still answers",
			// The SDK probes BEFORE it decides to close (command.js:337-349), and
			// a close after a failed write re-probes. Refusing the probe would
			// leave stdinOffset null and closeStdin would send offset 0 anyway
			// (:344) — so the honest answer is the total, with nothing written.
			accepted: 7, closed: true, wantSend: false, wantData: "",
		},

		// --- close ----------------------------------------------------------
		{
			name: "close after data",
			// command.js:341-347 sends close:true with no data and offset =
			// stdinOffset. There is no suffix here, so the write is skipped and
			// only the close happens.
			accepted: 7, offset: off(7), close: true,
			wantSend: false, wantClose: true,
		},
		{
			name: "close with a suffix writes it first",
			// accepted=0, offset=0: the whole buffer is new, so it must be
			// delivered before EOF or the tail is silently dropped.
			accepted: 0, offset: off(0), data: []byte("xyz"), close: true,
			wantSend: true, wantData: "xyz", wantClose: true,
		},
		{
			name: "close after a partial delivery sends only the rest",
			// accepted=2, offset=0: "xy" already landed, so only "z" is new.
			accepted: 2, offset: off(0), data: []byte("xyz"), close: true,
			wantSend: true, wantData: "z", wantClose: true,
		},
		{
			name: "close is idempotent",
			// A close on a pipe that is already closed answers with the total and
			// calls NOTHING: CloseStdin is not idempotent at the guest (a second
			// close is the guest's answer to give), so the route's repeatability
			// comes from plan declining the RPC.
			accepted: 7, closed: true, offset: off(7), close: true,
			wantSend: false, wantClose: false,
		},
		{
			name: "write on a closed pipe is unavailable",
			// Not 409 and not 422: this is the (400, command_stdin_unavailable)
			// pair pipe-stdin.js:93-97 treats as "stop piping".
			accepted: 7, closed: true, offset: off(7), data: []byte("more"),
			wantStatus: http.StatusBadRequest, wantSentinel: command.ErrStdinUnavailable,
		},
		{
			name: "resend on a closed pipe that carries nothing new is a 200",
			// accepted=7, offset=0, three bytes — all three are already in the
			// pipe, so there is nothing to deliver and the answer is the total.
			// This is the resend the SDK makes after a dropped connection
			// (api-client.js:445-450): a pipe that took everything then froze
			// did not refuse the data, and a 400 here would poison a working
			// command (command.js:377-379).
			accepted: 7, closed: true, offset: off(0), data: []byte("abc"),
			wantSend: false, wantData: "",
		},
		{
			name: "resend on a closed pipe beyond the total is unavailable",
			// accepted=2, offset=0, six bytes: four of them would be NEW data on
			// a pipe that is done. That is the refusal.
			accepted: 2, closed: true, offset: off(0), data: []byte("abcdef"),
			wantStatus: http.StatusBadRequest, wantSentinel: command.ErrStdinUnavailable,
		},

		// --- poison ---------------------------------------------------------
		{
			name:     "write on a poisoned pipe is unavailable",
			accepted: 3, poisoned: true, offset: off(3), data: []byte("more"),
			wantStatus: http.StatusBadRequest, wantSentinel: command.ErrStdinUnavailable,
		},
		{
			name: "probe on a poisoned pipe still answers the total",
			// A probe writes nothing, so the poison is not a reason to refuse
			// it; the count is still true.
			accepted: 3, poisoned: true, wantSend: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := command.NewCommandRegistry()
			rec := g.Put("sb", command.Meta{ID: "cmd_1"})
			// Seed the record's ledger through its public surface: the state is
			// what a sequence of requests would have left behind.
			if tc.accepted > 0 {
				rec.CommitStdin(tc.accepted)
			}
			if tc.closed {
				rec.MarkStdinClosed()
			}
			if tc.poisoned {
				rec.PoisonStdin()
			}

			got := rec.PlanStdin(tc.offset, tc.data, tc.close)

			if tc.wantStatus != 0 {
				if got.Err == nil {
					t.Fatalf("plan = %+v, want an error", got)
				}
				if !errors.Is(got.Err, tc.wantSentinel) {
					t.Fatalf("error = %v, want errors.Is(_, %v)", got.Err, tc.wantSentinel)
				}
				if got.Send {
					t.Fatal("a refused plan still sends to the guest")
				}
				return
			}

			if got.Err != nil {
				t.Fatalf("plan error = %v, want a success path", got.Err)
			}
			if got.Send != tc.wantSend {
				t.Fatalf("send = %v, want %v; plan %+v", got.Send, tc.wantSend, got)
			}
			if string(got.Data) != tc.wantData {
				t.Fatalf("data = %q, want %q", got.Data, tc.wantData)
			}
			if got.Close != tc.wantClose {
				t.Fatalf("close = %v, want %v", got.Close, tc.wantClose)
			}
			// An empty send would close the guest's pipe (rpc.rs:739-761), which
			// is never what "nothing to send" means.
			if got.Send && len(got.Data) == 0 {
				t.Fatal("plan sends an empty write; at the guest that CLOSES stdin")
			}
		})
	}
}

// TestStdinLedgerPlanIsPure: plan changes nothing, so a caller can refuse a
// request after planning it without having to undo a commit.
func TestStdinLedgerPlanIsPure(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})
	rec.CommitStdin(2)

	zero := 0
	_ = rec.PlanStdin(&zero, []byte("abcde"), true)

	accepted, closed, poisoned := rec.StdinSnapshot()
	if accepted != 2 || closed || poisoned {
		t.Fatalf("plan mutated the ledger: accepted=%d closed=%v poisoned=%v", accepted, closed, poisoned)
	}
}

// TestStdinLedgerCommitIsBounded: commit only ever moves forward. A caller that
// passes 0 (the guest accepted nothing) must not reopen a hole, and a negative
// count must never rewind the total.
func TestStdinLedgerCommitIsBounded(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})

	rec.CommitStdin(0)
	rec.CommitStdin(-5)
	if accepted, _, _ := rec.StdinSnapshot(); accepted != 0 {
		t.Fatalf("accepted = %d after committing 0 and -5, want 0", accepted)
	}
	rec.CommitStdin(4)
	if accepted, _, _ := rec.StdinSnapshot(); accepted != 4 {
		t.Fatalf("accepted = %d after committing 4, want 4", accepted)
	}
}
