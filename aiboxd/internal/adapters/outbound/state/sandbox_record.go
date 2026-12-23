package state

import (
	"encoding/json"
	"fmt"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

type attachmentJSON struct {
	NetworkID  string `json:"networkId"`
	TAP        string `json:"tap"`
	IP         string `json:"ip"`
	PrefixLen  int    `json:"prefixLen"`
	MAC        string `json:"mac"`
	HostPeer   string `json:"hostPeer,omitempty"`
	HostPeerIP string `json:"hostPeerIp,omitempty"`
	Uplink     string `json:"uplink,omitempty"`
}

type sandboxJSON struct {
	ID                string            `json:"id"`
	Image             string            `json:"image"`
	MemoryMiB         int               `json:"memoryMiB"`
	VCPUs             int               `json:"vcpus"`
	State             string            `json:"state"`
	Attachment        *attachmentJSON   `json:"attachment,omitempty"`
	MachineRef        int               `json:"machineRef,omitempty"`
	SessionEpoch      int               `json:"sessionEpoch"`
	CurrentSnapshotID string            `json:"currentSnapshotId,omitempty"`
	WritablePreserved bool              `json:"writablePreserved,omitempty"`
	SnapshottedAt     *time.Time        `json:"snapshottedAt,omitempty"`
	StopReason        string            `json:"stopReason,omitempty"`
	Ports             []int             `json:"ports,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
}

func encodeSandbox(rec sandbox.Record) sandboxJSON {
	out := sandboxJSON{
		ID:                rec.ID,
		Image:             rec.Image.String(),
		MemoryMiB:         int(rec.MemoryMiB),
		VCPUs:             int(rec.VCPUs),
		State:             rec.State.String(),
		MachineRef:        int(rec.MachineRef),
		SessionEpoch:      rec.SessionEpoch,
		CurrentSnapshotID: rec.CurrentSnapshotID,
		WritablePreserved: rec.WritablePreserved,
		SnapshottedAt:     timePtr(rec.SnapshottedAt),
		StopReason:        rec.StopReason,
		Ports:             rec.Ports,
		Env:               rec.Env,
	}
	if rec.Attachment != nil {
		a := rec.Attachment
		out.Attachment = &attachmentJSON{
			NetworkID:  a.NetworkID,
			TAP:        a.TAP,
			IP:         a.IP,
			PrefixLen:  a.PrefixLen,
			MAC:        a.MAC,
			HostPeer:   a.HostPeer,
			HostPeerIP: a.HostPeerIP,
			Uplink:     a.Uplink,
		}
	}
	return out
}

func decodeSandboxes(name string, raw []byte) ([]sandbox.Record, error) {
	items, err := decodeHeader(name, raw)
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.Record, 0, len(items))
	for i, item := range items {
		var in sandboxJSON
		if err := json.Unmarshal(item, &in); err != nil {
			return nil, fmt.Errorf("%s: record %d: malformed record: %w", name, i, err)
		}
		rec, err := decodeSandbox(in)
		if err != nil {
			return nil, fmt.Errorf("%s: record %d: %w", name, i, err)
		}
		out = append(out, rec)
	}
	return out, nil
}

func decodeSandbox(in sandboxJSON) (sandbox.Record, error) {
	if err := sandbox.ValidateSandboxID(in.ID); err != nil {
		return sandbox.Record{}, fmt.Errorf("record %q: %w", in.ID, err)
	}
	state, err := sandbox.ParseState(in.State)
	if err != nil {
		return sandbox.Record{}, fmt.Errorf("record %q: %w", in.ID, err)
	}
	ref, err := image.ParseImageRef(in.Image)
	if err != nil {
		return sandbox.Record{}, fmt.Errorf("record %q: %w", in.ID, err)
	}
	rec := sandbox.Record{
		ID:                in.ID,
		Image:             ref,
		MemoryMiB:         sandbox.MemoryMiB(in.MemoryMiB),
		VCPUs:             sandbox.VCPUs(in.VCPUs),
		State:             state,
		MachineRef:        sandbox.MachineRef(in.MachineRef),
		SessionEpoch:      in.SessionEpoch,
		CurrentSnapshotID: in.CurrentSnapshotID,
		WritablePreserved: in.WritablePreserved,
		SnapshottedAt:     timeFromPtr(in.SnapshottedAt),
		StopReason:        in.StopReason,
		Ports:             in.Ports,
		Env:               in.Env,
	}
	if in.Attachment != nil {
		rec.Attachment = &sandbox.AttachmentSpec{
			NetworkID:  in.Attachment.NetworkID,
			TAP:        in.Attachment.TAP,
			IP:         in.Attachment.IP,
			PrefixLen:  in.Attachment.PrefixLen,
			MAC:        in.Attachment.MAC,
			HostPeer:   in.Attachment.HostPeer,
			HostPeerIP: in.Attachment.HostPeerIP,
			Uplink:     in.Attachment.Uplink,
		}
	}
	if _, err := sandbox.NewSandboxFromRecord(rec); err != nil {
		return sandbox.Record{}, fmt.Errorf("record %q: %w", in.ID, err)
	}
	return rec, nil
}

// timePtr serializes a timestamp in UTC, normalizing its location. The same
// instant round-trips (compare with time.Time.Equal, not DeepEqual: the
// original Location is not preserved), and a zero time is omitted as nil.
func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func timeFromPtr(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}
