package state

import (
	"encoding/json"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

type snapshotJSON struct {
	ID              string     `json:"id"`
	SourceSessionID string     `json:"sourceSessionId,omitempty"`
	SourceSandboxID string     `json:"sourceSandboxId,omitempty"`
	Region          string     `json:"region,omitempty"`
	Image           string     `json:"image,omitempty"`
	SizeBytes       int64      `json:"sizeBytes,omitempty"`
	CreatedAt       *time.Time `json:"createdAt,omitempty"`
	UpdatedAt       *time.Time `json:"updatedAt,omitempty"`
	ExpiresAt       *time.Time `json:"expiresAt,omitempty"`
	CreationMethod  string     `json:"creationMethod,omitempty"`
	ParentID        string     `json:"parentId,omitempty"`
	Status          string     `json:"status"`
}

func encodeSnapshot(rec snapshot.Snapshot) snapshotJSON {
	return snapshotJSON{
		ID:              rec.ID,
		SourceSessionID: rec.SourceSessionID,
		SourceSandboxID: rec.SourceSandboxID,
		Region:          rec.Region,
		Image:           rec.Image,
		SizeBytes:       rec.SizeBytes,
		CreatedAt:       timePtr(rec.CreatedAt),
		UpdatedAt:       timePtr(rec.UpdatedAt),
		ExpiresAt:       timePtr(rec.ExpiresAt),
		CreationMethod:  rec.CreationMethod,
		ParentID:        rec.ParentID,
		Status:          string(rec.Status),
	}
}

func decodeSnapshots(name string, raw []byte) ([]snapshot.Snapshot, error) {
	items, err := decodeHeader(name, raw)
	if err != nil {
		return nil, err
	}
	out := make([]snapshot.Snapshot, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for i, item := range items {
		var in snapshotJSON
		if err := json.Unmarshal(item, &in); err != nil {
			return nil, fmt.Errorf("%s: record %d: malformed record: %w", name, i, err)
		}
		rec, err := decodeSnapshot(in)
		if err != nil {
			return nil, fmt.Errorf("%s: record %d: %w", name, i, err)
		}
		if _, dup := seen[rec.ID]; dup {
			return nil, fmt.Errorf("%s: record %d: duplicate snapshot id %q", name, i, rec.ID)
		}
		seen[rec.ID] = struct{}{}
		out = append(out, rec)
	}
	return out, nil
}

func decodeSnapshot(in snapshotJSON) (snapshot.Snapshot, error) {
	if err := snapshot.ValidateSnapshotID(in.ID); err != nil {
		return snapshot.Snapshot{}, fmt.Errorf("record %q: %w", in.ID, err)
	}
	if in.SourceSandboxID != "" {
		if err := sandbox.ValidateSandboxID(in.SourceSandboxID); err != nil {
			return snapshot.Snapshot{}, fmt.Errorf("record %q: invalid source sandbox id %q: %w", in.ID, in.SourceSandboxID, err)
		}
	}
	if in.ParentID != "" {
		if err := snapshot.ValidateSnapshotID(in.ParentID); err != nil {
			return snapshot.Snapshot{}, fmt.Errorf("record %q: invalid parent snapshot id %q: %w", in.ID, in.ParentID, err)
		}
	}
	status := snapshot.SnapshotStatus(in.Status)
	if status != snapshot.SnapshotStatusCreated && status != snapshot.SnapshotStatusDeleted {
		return snapshot.Snapshot{}, fmt.Errorf("record %q: unknown snapshot status %q", in.ID, in.Status)
	}
	return snapshot.Snapshot{
		ID:              in.ID,
		SourceSessionID: in.SourceSessionID,
		SourceSandboxID: in.SourceSandboxID,
		Region:          in.Region,
		Image:           in.Image,
		SizeBytes:       in.SizeBytes,
		CreatedAt:       timeFromPtr(in.CreatedAt),
		UpdatedAt:       timeFromPtr(in.UpdatedAt),
		ExpiresAt:       timeFromPtr(in.ExpiresAt),
		CreationMethod:  in.CreationMethod,
		ParentID:        in.ParentID,
		Status:          status,
	}, nil
}
