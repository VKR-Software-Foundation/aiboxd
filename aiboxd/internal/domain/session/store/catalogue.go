package store

import (
	"fmt"
	"sort"
	"sync"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session/model"
)

// Catalogue is the in-process history of ended sessions. It stores one record
// per session id and can be attached to a sandbox repo, where it observes every
// change and appends the session that ended when a sandbox's epoch advances.
type Catalogue struct {
	mu       sync.RWMutex
	records  map[string]model.Record
	epochs   map[string]int
	viewFn   func(sandboxID string) model.ViewData
	onChange func()
}

// NewCatalogue returns an empty catalogue.
func NewCatalogue() *Catalogue {
	return &Catalogue{
		records: map[string]model.Record{},
		epochs:  map[string]int{},
	}
}

// SetOnChange installs the hook run after a successful Append. It is called
// outside the catalogue lock; Load does not fire it because a restore happens
// before the persistence hook is wired.
func (c *Catalogue) SetOnChange(fn func()) {
	c.mu.Lock()
	c.onChange = fn
	c.mu.Unlock()
}

// Append validates rec, stores it under its id (replacing an earlier record
// with the same id) and fires the change hook.
func (c *Catalogue) Append(rec model.Record) error {
	if err := model.ValidateRecord(rec); err != nil {
		return err
	}
	c.put(rec)
	return nil
}

// put stores an already-valid rec under its id and fires the change hook. It is
// the half Append shares with observe, whose record is valid by construction:
// the id is rendered from a validated sandbox id and a positive epoch, the
// sandbox id is that same id, and the status is the known stopped constant —
// exactly the three fields ValidateRecord checks — so there is no rejection for
// the observer to discard.
func (c *Catalogue) put(rec model.Record) {
	c.mu.Lock()
	c.records[rec.ID] = rec
	hook := c.onChange
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// Load validates the whole batch before replacing the catalogue, so a single
// invalid or duplicate record leaves the current history untouched. It does not
// fire the change hook.
func (c *Catalogue) Load(records []model.Record) error {
	next := make(map[string]model.Record, len(records))
	for _, rec := range records {
		if err := model.ValidateRecord(rec); err != nil {
			return err
		}
		if _, dup := next[rec.ID]; dup {
			return fmt.Errorf("%w: duplicate session id %q", model.ErrInvalidRecord, rec.ID)
		}
		next[rec.ID] = rec
	}
	c.mu.Lock()
	c.records = next
	c.mu.Unlock()
	return nil
}

// Records returns a copy of every record, ordered by createdAt and then by id
// so a list is deterministic across map iteration.
func (c *Catalogue) Records() []model.Record {
	c.mu.RLock()
	out := make([]model.Record, 0, len(c.records))
	for _, rec := range c.records {
		out = append(out, rec)
	}
	c.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Attach registers the catalogue as an observer on repo and seeds the epoch of
// every sandbox already stored, so a restored sandbox does not fabricate a
// record for an epoch this catalogue never saw.
func (c *Catalogue) Attach(repo *sandbox.Repo, viewFn func(sandboxID string) model.ViewData) {
	if repo == nil {
		panic("session: Attach needs a sandbox repo")
	}
	if viewFn == nil {
		panic("session: Attach needs a view function")
	}
	c.mu.Lock()
	c.viewFn = viewFn
	c.mu.Unlock()

	repo.AddOnChange(c.observe)

	for _, id := range repo.IDs() {
		sb, err := repo.Get(id)
		if err != nil {
			continue
		}
		c.mu.Lock()
		if _, seen := c.epochs[id]; !seen {
			c.epochs[id] = sb.CurrentSessionEpoch()
		}
		c.mu.Unlock()
	}
}

// observe appends the session that ended when sb's epoch advanced. The first
// sighting of a sandbox only records its current epoch; a mutation that did not
// advance the epoch appends nothing.
func (c *Catalogue) observe(sb *sandbox.Sandbox) {
	id := sb.ID()
	epoch := sb.CurrentSessionEpoch()

	c.mu.Lock()
	prev, seen := c.epochs[id]
	if !seen {
		c.epochs[id] = epoch
		c.mu.Unlock()
		return
	}
	if epoch <= prev {
		c.mu.Unlock()
		return
	}
	c.epochs[id] = epoch
	viewFn := c.viewFn
	c.mu.Unlock()

	if viewFn == nil {
		return
	}
	v := viewFn(id)
	rec := model.Record{
		ID:               sandbox.SessionID(id, prev),
		SandboxID:        id,
		ProjectID:        v.ProjectID,
		Memory:           int64(sb.MemoryMiB()),
		VCPUs:            int(sb.VCPUs()),
		Region:           v.Region,
		Timeout:          v.Timeout,
		Cwd:              v.Cwd,
		Status:           model.StatusStopped,
		RequestedAt:      v.RequestedAt,
		CreatedAt:        v.CreatedAt,
		UpdatedAt:        v.UpdatedAt,
		StopReason:       sb.StopReason(),
		SourceSnapshotID: v.SourceSnapshotID,
	}
	if rec.StopReason != "" {
		rec.StoppedAt = v.UpdatedAt
	}
	if at := sb.SnapshottedAt(); !at.IsZero() {
		rec.SnapshottedAt = at.UnixMilli()
	}
	// Valid by construction (see put), so it is stored directly; there is no
	// validation failure to discard.
	c.put(rec)
}
