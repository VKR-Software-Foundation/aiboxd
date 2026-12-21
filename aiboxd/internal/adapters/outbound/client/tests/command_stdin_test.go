package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// This file pins client.Stdin against the REAL server semantics, read out of
// handlers/stdin.go and domain/command/store/ledger.go rather than invented:
//
//   - The body is a commandStdinRequest (dto.go:234-238): all THREE keys are
//     pointers, data is []byte (base64 on the wire for free), and "absent" is a
//     different request from "zero".
//   - `{}` is a PROBE: an empty WriteStdin CLOSES stdin at the guest
//     (rpc.rs:739-761), so a client MUST probe with an empty body and never with
//     `data:""` (handlers/stdin.go:77-94, store/ledger.go:102).
//   - `offset` is a STREAM position the client advances by bytesWritten
//     (command.js:317), and the server refuses a write whose offset is past what
//     it has accepted as a GAP, 400 bad_request (store/ledger.go:139-142).
//   - A SHORT write answers 200 with bytesWritten smaller than what was sent and
//     POISONS the pipe (handlers/stdin.go:119-125): the client must notice and
//     stop, because the tail is gone.
//   - On EOF the client closes with `{"offset":N,"close":true}` unless told not
//     to (handlers/stdin.go:127-136, command.js:341-347).

// stdinServer records every request body it received, in order, and answers the
// way the server does: an increasing running total after each accepted write.
type stdinServer struct {
	mu       sync.Mutex
	bodies   []map[string]any
	rawData  [][]byte // the decoded data of each body that carried some
	accepted int
	// shortWriteAfter, when >= 0, makes the server accept only that many bytes of
	// the write at that index and answer a shorter total — the poisoned-pipe case.
	shortWriteAfter int
	writes          int
}

func newStdinServer() *stdinServer { return &stdinServer{shortWriteAfter: -1} }

func (s *stdinServer) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.bodies = append(s.bodies, body)

		// data is base64 on the wire (encoding/json marshals []byte that way); the
		// map decodes it as a string here, so a test can inspect the bytes.
		if raw, ok := body["data"].(string); ok {
			dec, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				t := "the data field is not standard base64: " + err.Error()
				http.Error(w, t, http.StatusBadRequest)
				return
			}
			s.rawData = append(s.rawData, dec)
			s.writes++
			n := len(dec)
			if s.shortWriteAfter >= 0 && n > s.shortWriteAfter {
				n = s.shortWriteAfter
			}
			s.accepted += n
		}

		// The answer: CommandStdinResponse{command, bytesWritten} (dto.go:200-203).
		out := map[string]any{
			"command": map[string]any{
				"id": "cmd_in", "name": "/bin/cat", "args": []any{},
				"cwd": "/", "sessionId": "sess_sb-7", "exitCode": nil, "startedAt": 1,
			},
			"bytesWritten": s.accepted,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}
}

// TestStdinProbesWithAnEmptyBodyFirst is the probe rule: the FIRST request is
// `{}` and nothing else, because a data field on the first request would be
// written AND, if empty, would close stdin at the guest.
//
// MUTATION: skip the probe and send data first → red, because bodies[0] carries
// data. Send `data:""` as the probe → red, because on the wire that decodes to an
// empty slice the guest closes on.
func TestStdinProbesWithAnEmptyBodyFirst(t *testing.T) {
	srv := newStdinServer()
	c := newClient(t, srv.handler())

	_, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("hello"), client.StdinOptions{Close: true})
	if err != nil {
		t.Fatalf("Stdin: %v", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if len(srv.bodies) < 2 {
		t.Fatalf("the client sent %d requests; it must probe, then write", len(srv.bodies))
	}
	if len(srv.bodies[0]) != 0 {
		t.Errorf("the first request is %v, want {}: the probe must carry no keys so it cannot "+
			"write (or close) anything", srv.bodies[0])
	}
}

// TestStdinSendsExplicitOffsetsAndAdvancesByBytesWritten pins the offset
// discipline: the first write carries offset 0, the second carries the running
// total the server reported, and data is base64.
//
// MUTATION: omit offset (treat it as "unknown") → red, because the server reads
// an absent offset as 0 and the second write would resend from the start.
func TestStdinSendsExplicitOffsetsAndAdvancesByBytesWritten(t *testing.T) {
	srv := newStdinServer()
	c := newClient(t, srv.handler())

	vf := strings.NewReader("abcdef")
	if _, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in", io.NopCloser(vf),
		client.StdinOptions{Close: true, ChunkSize: 2}); err != nil {
		t.Fatalf("Stdin: %v", err)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()
	// bodies: probe, then three 2-byte writes, then the close.
	var writes []map[string]any
	for _, b := range srv.bodies {
		if _, ok := b["data"]; ok {
			writes = append(writes, b)
		}
	}
	if len(writes) != 3 {
		t.Fatalf("the client sent %d data requests for a 6-byte stdin at chunk 2, want 3: %v",
			len(writes), srv.bodies)
	}
	wantOffsets := []float64{0, 2, 4}
	for i, b := range writes {
		off, ok := b["offset"]
		if !ok {
			t.Fatalf("write %d has no offset: %v", i, b)
		}
		if off.(float64) != wantOffsets[i] {
			t.Errorf("write %d carried offset %v, want %v", i, off, wantOffsets[i])
		} // base64 of the two bytes, which is what Buffer.toString("base64") sends.
		raw, _ := base64.StdEncoding.DecodeString(b["data"].(string))
		at := int(wantOffsets[i])
		if want := "abcdef"[at : at+2]; string(raw) != want {
			t.Errorf("write %d carried %q, want %q", i, raw, want)
		}
	}
}

// TestStdinChunksAtTheDefaultSize pins client.StdinChunkBytes = 512 KiB: a 512 KiB+1
// input is TWO writes, not one, and not 512 KiB of single-byte writes.
//
// MUTATION: use an unbounded chunk → red, because the server receives one write.
func TestStdinChunksAtTheDefaultSize(t *testing.T) {
	srv := newStdinServer()
	c := newClient(t, srv.handler())

	in := bytes.Repeat([]byte("x"), client.StdinChunkBytes+1)
	if _, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		bytes.NewReader(in), client.StdinOptions{Close: true}); err != nil {
		t.Fatalf("Stdin: %v", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.writes != 2 {
		t.Errorf("a %d-byte stdin arrived in %d writes, want 2 (chunks of %d)",
			len(in), srv.writes, client.StdinChunkBytes)
	}
}

// TestStdinClosesOnEOFByDefault pins the close request: after EOF the client
// sends `{"offset":N,"close":true}` and NO data, because a data-less close is what
// CloseStdin is (ledger.go:158-168: an empty suffix means no write).
//
// MUTATION: omit the close → red. Send data on the close → red, because the
// ledger treats a close with a suffix as "write then close" and a resend is not
// what the client means at EOF.
func TestStdinClosesOnEOFByDefault(t *testing.T) {
	srv := newStdinServer()
	c := newClient(t, srv.handler())

	if _, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("hi"), client.StdinOptions{Close: true}); err != nil {
		t.Fatalf("Stdin: %v", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	last := srv.bodies[len(srv.bodies)-1]
	if last["close"] != true {
		t.Errorf("the final request is %v, want a close:true", last)
	}
	if _, ok := last["data"]; ok {
		t.Errorf("the close request carries data %v; a close is not a write", last["data"])
	}
	if got, _ := last["offset"].(float64); got != 2 {
		t.Errorf("the close carried offset %v, want 2 (the bytes already accepted)", last["offset"])
	}
}

// TestStdinLeaveOpenSkipsTheClose is the -no-close path: the writes happen, the
// close does not, so the command keeps reading.
//
// MUTATION: always close → red, because the last request then carries close:true.
func TestStdinLeaveOpenSkipsTheClose(t *testing.T) {
	srv := newStdinServer()
	c := newClient(t, srv.handler())

	if _, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("hi"), client.StdinOptions{Close: false}); err != nil {
		t.Fatalf("Stdin: %v", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for i, b := range srv.bodies {
		if v, ok := b["close"]; ok && v == true {
			t.Errorf("request %d carried close:true though Close was false: %v", i, b)
		}
	}
}

// TestStdinStopsOnAShortWrite is the poisoned-pipe rule: when the server accepts
// FEWER bytes than were sent, the tail is gone from the server's memory, so the
// client must stop and say so rather than advance the offset past a hole.
//
// MUTATION: cap the offset at the bytes written and keep going → red, because a
// "success" is returned for a stdin that lost bytes.
func TestStdinStopsOnAShortWrite(t *testing.T) {
	srv := newStdinServer()
	srv.shortWriteAfter = 2 // take two of the first chunk's bytes, then stop
	c := newClient(t, srv.handler())

	res, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("abcdef"), client.StdinOptions{Close: true, ChunkSize: 4})
	if err == nil {
		t.Fatalf("a short write reported success with %d bytes written", res.BytesWritten)
	}
	if res.BytesWritten != 2 {
		t.Errorf("StdinResult.BytesWritten = %d, want 2: the total is what the server actually "+
			"accepted", res.BytesWritten)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if srv.writes != 1 {
		t.Errorf("the client made %d writes after a short write, want 1: it must stop", srv.writes)
	}
	// And it did not send a close after a poisoned pipe, because the pipe refuses
	// writes and the total is what it reports (ledger.go:153-156); the close is
	// still answered, so sending one is legal but pointless. The assertion that
	// matters is the stop above.
}

// TestStdinRejectsANegativeBytesWritten is the poisoned-counter rule: the answer's
// bytesWritten is a POSITION, so a negative one is not a low count to clamp — it is
// a number no offset can be measured from. Advancing offset to it would send the
// next request at a negative position, which the ledger reads as a different
// request entirely.
//
// MUTATION: drop the explicit guard and keep the short-write test as the only
// bound → red, because `res.BytesWritten >= 0` is false, the short-write branch is
// skipped, offset becomes -1 and a second request is sent.
func TestStdinRejectsANegativeBytesWritten(t *testing.T) {
	var mu sync.Mutex
	var bodies int
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bodies++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// The probe answers a running total of 0; the first write answers -1.
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := 0
		if _, ok := body["data"]; ok {
			n = -1
		}
		io.WriteString(w, `{"command":{"id":"cmd_in","name":"/bin/cat","args":[],`+
			`"cwd":"/","sessionId":"sess_sb-7","exitCode":null,"startedAt":1},`+
			`"bytesWritten":`+strconv.Itoa(n)+`}`)
	})

	res, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("abcdef"), client.StdinOptions{Close: true, ChunkSize: 6})
	if err == nil {
		t.Fatalf("a negative bytesWritten reported success with %d bytes", res.BytesWritten)
	}
	if !strings.Contains(err.Error(), "-1") {
		t.Errorf("the error is %q; it must name the negative count the daemon reported", err)
	}
	if res.BytesWritten < 0 {
		t.Errorf("StdinResult.BytesWritten = %d; a negative position was handed back to the caller",
			res.BytesWritten)
	}
	mu.Lock()
	defer mu.Unlock()
	if bodies != 2 {
		t.Errorf("the client sent %d requests, want 2 (the probe and the one refused write): "+
			"a negative count must stop the feed, not advance it", bodies)
	}
}

// TestStdinRejectsANegativeProbeBytesWritten is the same rule for the PROBE: its
// bytesWritten is the offset every later request is built from, so a negative one
// must be refused before the first write is sent — not carried into it.
//
// MUTATION: assign offset := res.BytesWritten after the probe with no guard → red,
// because the client then sends a write at a negative offset (or sends at all)
// instead of stopping after the probe.
func TestStdinRejectsANegativeProbeBytesWritten(t *testing.T) {
	var mu sync.Mutex
	var bodies int
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		bodies++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// The probe itself answers -1.
		io.WriteString(w, `{"command":{"id":"cmd_in","name":"/bin/cat","args":[],`+
			`"cwd":"/","sessionId":"sess_sb-7","exitCode":null,"startedAt":1},`+
			`"bytesWritten":-1}`)
	})

	res, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("abcdef"), client.StdinOptions{Close: true, ChunkSize: 6})
	if err == nil {
		t.Fatalf("a negative probe bytesWritten reported success with %d bytes",
			res.BytesWritten)
	}
	if !strings.Contains(err.Error(), "-1") {
		t.Errorf("the error is %q; it must name the negative count the daemon reported", err)
	}
	if res.BytesWritten < 0 {
		t.Errorf("StdinResult.BytesWritten = %d; a negative position was handed back to the caller",
			res.BytesWritten)
	}
	mu.Lock()
	defer mu.Unlock()
	if bodies != 1 {
		t.Errorf("the client sent %d requests, want 1 (the probe only): a negative probe "+
			"position must stop the feed before any write or close", bodies)
	}
}

// TestStdinPropagatesABadRequest pins the error path: a 400 the daemon names is a
// *client.Error carrying that code, so a caller can tell a gap in its offsets from an
// unreachable daemon.
//
// MUTATION: return a generic error → red on errors.As.
func TestStdinPropagatesABadRequest(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"code":"bad_request",`+
			`"message":"stdin offset 9 is past the 0 bytes already accepted"}}`)
	})

	_, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader("hi"), client.StdinOptions{Close: true})
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the 400 is %T (%v), not a *client.Error", err, err)
	}
	if apiErr.Code != "bad_request" {
		t.Errorf("Error.Code = %q, want bad_request", apiErr.Code)
	}
}

// TestStdinNeverSendsEmptyData is the guest-side-close trap made explicit: no
// request body may ever carry a data key whose value decodes to zero bytes. The
// probe's absence and the close's absence are the only legal spellings of "no
// bytes".
//
// MUTATION: send the chunk even when it is empty (e.g. an empty reader) → red.
func TestStdinNeverSendsEmptyData(t *testing.T) {
	srv := newStdinServer()
	c := newClient(t, srv.handler())

	if _, err := c.Stdin(context.Background(), "sess_sb-7", "cmd_in",
		strings.NewReader(""), client.StdinOptions{Close: true}); err != nil {
		t.Fatalf("Stdin(empty): %v", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for i, b := range srv.bodies {
		if raw, ok := b["data"]; ok {
			if s, _ := raw.(string); s == "" {
				t.Errorf("request %d carries an empty data field %v, which the guest would read "+
					"as a CLOSE", i, raw)
			}
		}
	}
}
