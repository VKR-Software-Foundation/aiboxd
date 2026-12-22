package wire

// Snapshot is one explicit snapshot as the wire describes it (the daemon's
// SnapshotDTO, which mirrors the SDK's validator: id, sourceSessionId, region,
// status, sizeBytes, createdAt and updatedAt are REQUIRED; the rest are not).
//
// Times are int64 MILLISECONDS, like every other time on this wire. ExpiresAt is
// a pointer for Session's reason: 0 is a real timestamp, so its absence needs
// its own spelling.
type Snapshot struct {
	ID              string   `json:"id"`
	SourceSessionID string   `json:"sourceSessionId"`
	Region          string   `json:"region"`
	Status          string   `json:"status"`
	SizeBytes       int64    `json:"sizeBytes"`
	CreatedAt       int64    `json:"createdAt"`
	UpdatedAt       int64    `json:"updatedAt"`
	Regions         []string `json:"regions,omitempty"`
	ExpiresAt       *int64   `json:"expiresAt,omitempty"`
	LastUsedAt      *int64   `json:"lastUsedAt,omitempty"`
	CreationMethod  string   `json:"creationMethod,omitempty"`
	ParentID        string   `json:"parentId,omitempty"`
}
