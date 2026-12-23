package session

import (
	"aiboxd/internal/domain/session/model"
	"aiboxd/internal/domain/session/store"
)

// The facade re-exports the slice's types and the catalogue constructor, so an
// adapter names one package and the layer split stays internal.

// Record is the stored description of one ended session.
type Record = model.Record

// Status is the wire lifecycle status a record carries.
type Status = model.Status

// ViewData is the per-sandbox wire data the catalogue reads when it appends an
// ended session.
type ViewData = model.ViewData

// StatusStopped is the status of a session that has ended.
const StatusStopped = model.StatusStopped

// ValidateRecord checks a record's invariant fields.
func ValidateRecord(r Record) error { return model.ValidateRecord(r) }

// Catalogue is the ended-session history.
type Catalogue = store.Catalogue

// NewCatalogue returns an empty catalogue.
func NewCatalogue() *Catalogue { return store.NewCatalogue() }
