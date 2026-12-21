// Package fake provides in-memory implementations of every port, with call
// recording, so use cases can be exercised without root, without Firecracker
// and without network.
//
// This package is the production in-memory backend selected by -backend=fake
// and also a test double; that is deliberate, so the CLI runs anywhere. It is
// NOT a stand-in for a real adapter — it models no kernel behaviour and makes
// no claims about one.
package fake

import "sync"

// Recorder is the shared call log. Every fake appends to the same recorder so
// assertions can be made about cross-adapter ordering, which is the whole point
// of the compensation tests.
//
// It is MUTEX-guarded, not lock-free. The fakes are driven from several
// goroutines: the command route starts a stream, then reads Wait and Close from
// handler goroutines, and the pump writes nothing but the recorder is touched
// from Start/Wait/Close concurrently. An unsynchronised append from two of those
// is a data race, and `go test -race` is part of the gate — so the guard is here
// rather than in a rule the caller has to remember.
type Recorder struct {
	mu    sync.Mutex
	calls []string
}

// NewRecorder returns an empty recorder.
func NewRecorder() *Recorder { return &Recorder{} }

// Record appends one call label, e.g. "runtime.Boot".
//
// A nil Recorder is ignored, which is what makes an unset recorder usable in a
// test that does not assert on ordering.
func (r *Recorder) Record(call string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

// Calls returns a copy of the recorded labels in call order.
func (r *Recorder) Calls() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.calls))
	copy(out, r.calls)
	return out
}

// Reset clears the log, so a test can assert one phase at a time.
func (r *Recorder) Reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

// RecordInto appends line to dst under the recorder's lock. It exists so a
// caller that keeps a SECOND log beside the call log (a test logger) shares one
// mutex instead of carrying its own: two logs written from two goroutines with
// two locks is the race this avoids.
func (r *Recorder) RecordInto(line string, dst *[]string) {
	if r == nil {
		*dst = append(*dst, line)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	*dst = append(*dst, line)
}

// Locked returns a copy of src under the recorder's lock, the read half of
// RecordInto.
func (r *Recorder) Locked(src []string) []string {
	if r == nil {
		out := make([]string, len(src))
		copy(out, src)
		return out
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(src))
	copy(out, src)
	return out
}
