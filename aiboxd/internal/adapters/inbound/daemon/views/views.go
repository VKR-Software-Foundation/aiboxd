// Package views holds the two pieces of per-sandbox state the wire needs and the
// domain deliberately does not carry: the view store (region, timeout, cwd and
// the timestamps the SDK echoes back) and the image map that turns a
// Vercel-managed image name into an OCI reference this host boots.
//
// Both are pure functions over adapter-local data: a store keyed by sandbox id,
// and a table plus its lookup rules. Neither reaches a use case and neither owns
// a route; they are what a handler consults to render a body.
package views

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// The view store: the wire fields the domain has no business carrying, plus the
// in-process ordering this adapter needs to answer a list consistently.

// View is the per-sandbox record of what a client asked for and when. Every
// field here is a WIRE field. None of it belongs in internal/domain: region,
// timeout and cwd describe a session the way the SDK reads it, the domain may
// not import time (domain/imports_test.go), and putting wire lifecycle data in
// the aggregate would create a second source of truth beside the state machine.
//
// It is adapter-local and deliberately not a port: persistence is out of scope,
// and an in-memory process is the only lifecycle these values
// share with the sandbox they describe.
type View struct {
	// SandboxID is the key this record was stored under, carried in the record
	// as well so a list can iterate records without holding the map key.
	SandboxID   string
	Region      string
	Timeout     int64
	Cwd         string
	RequestedAt int64
	CreatedAt   int64
	UpdatedAt   int64
	// TeamID and ProjectID are RECORDED, NEVER AUTHORIZED ON (decision #1974).
	// They are echoed nowhere and scope nothing: the sandbox repo stays one
	// flat namespace. Their only use is the list filter, which is a
	// convenience for the client, not isolation.
	TeamID    string
	ProjectID string
	// Env is the create-time environment. It is kept because it is part of
	// what the client asked for and nothing else holds it.
	Env map[string]string
	// SourceSnapshotID is the snapshot a create booted from, when it named one.
	// It is recorded because the wire session reports it (sourceSnapshotId) and
	// nothing on the aggregate distinguishes "booted from a snapshot" from
	// "adopted the snapshot as its current one" once the create has finished.
	SourceSnapshotID string
	// Seq orders records by creation within this process. It exists because
	// timestamps come from the wall clock and two creates in the same
	// millisecond would otherwise have no defined order.
	Seq uint64
}

// Store is the in-memory map from sandbox id to View, with a
// monotonic-per-process sequence for ids.
//
// A mutex, not a sync.Map: the records are few and the operations short, so the
// contention argument for the specialised type does not apply and the simpler
// one is easier to reason about.
type Store struct {
	mu   sync.RWMutex
	m    map[string]View
	next uint64
}

// NewStore returns an empty view store.
func NewStore() *Store { return &Store{m: map[string]View{}} }

// Put records v under id, assigning it the next sequence number, and returning
// that number. The env map is copied so neither the caller nor a later Get can
// reach through to the stored value.
func (s *Store) Put(id string, v View) uint64 {
	if v.Env != nil {
		env := make(map[string]string, len(v.Env))
		for k, val := range v.Env {
			env[k] = val
		}
		v.Env = env
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	v.Seq = s.next
	v.SandboxID = id
	s.m[id] = v
	return v.Seq
}

// Get returns the view for id and whether one was recorded. The env map is
// copied for the same reason Put copies it.
func (s *Store) Get(id string) (View, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.m[id]
	if !ok {
		return View{}, false
	}
	if v.Env != nil {
		env := make(map[string]string, len(v.Env))
		for k, val := range v.Env {
			env[k] = val
		}
		v.Env = env
	}
	return v, true
}

// Delete removes the view for id, if one was recorded. The delete route calls
// it so a removed sandbox is no longer enumerated by this store.
func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, id)
}

// All returns every recorded view, ordered by sequence, with each env map
// copied. The order is the list order, so a list response is stable.
func (s *Store) All() []View {
	s.mu.RLock()
	out := make([]View, 0, len(s.m))
	for _, v := range s.m {
		out = append(out, v)
	}
	s.mu.RUnlock()

	slices.SortFunc(out, func(a, b View) int { return cmp.Compare(a.Seq, b.Seq) })
	for i := range out {
		if out[i].Env == nil {
			continue
		}
		env := make(map[string]string, len(out[i].Env))
		for k, val := range out[i].Env {
			env[k] = val
		}
		out[i].Env = env
	}
	return out
}

// NowMillis is the timestamp source for every wire time. Milliseconds because
// the SDK's zod schema is z.number() and every captured value is milliseconds
// (capture.jsonl:2).
func NowMillis() int64 { return time.Now().UnixMilli() }

// The wire session id is NOT derived here. It is sandbox.SessionID(sandboxID,
// epoch), reached through Sandbox.CurrentSessionID, because a sandbox now serves
// several boot epochs under one name: resume moves Stopped → Booting and
// increments the epoch (domain/sandbox/model/state.go:46-72, sandbox_transition.go:30-41), so `sess_<id>` alone would
// describe two different boots. Deriving it from the sandbox id here — the
// pre-resume sessionIDFor — was sound only while StateStopped was terminal, and
// it is exactly the assumption resume reversed.
//
// The inverse (sandboxIDFor) is gone for the same reason: stripping the "sess_"
// prefix reads "sess_sb-1_2" as the sandbox "sb-1_2". Session-scoped routes
// parse the id STRICTLY through sandbox.ParseSessionID and resolve the sandbox
// through the repo; see SessionTarget in handlers/shared/session.go.
