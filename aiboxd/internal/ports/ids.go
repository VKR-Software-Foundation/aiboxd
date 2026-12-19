package ports

// IDGenerator mints identifiers for sandboxes.
type IDGenerator interface {
	// NewID returns an identifier acceptable to domain.NewSandbox.
	NewID() string
	// NewSnapshotID returns an identifier acceptable to
	// domain.ValidateSnapshotID. It is a separate method rather than a second
	// NewID call because a snapshot id is not a sandbox id: it names an
	// immutable artifact and must never be reused, while a sandbox id is
	// client-chosen and may be handed out once.
	NewSnapshotID() string
}
