package tests

import (
	"io"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
)

// endlessLayerReader never reaches EOF, so only a bounded reader can stop it.
type endlessLayerReader struct{}

func (endlessLayerReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

// finiteLayerReader yields data and then EOF.
type finiteLayerReader struct {
	data []byte
}

func (r *finiteLayerReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// TestReadLayerRefusesALayerOverTheLimit is the regression pin for an
// unbounded io.ReadAll of an OCI layer: an oversized layer must be refused
// rather than growing memory without limit.
func TestReadLayerRefusesALayerOverTheLimit(t *testing.T) {
	got, err := registry.ReadLayer(endlessLayerReader{}, 16)
	if err == nil {
		t.Fatalf("ReadLayer(over limit) = %d bytes, nil error; want a refusal", len(got))
	}
	if got != nil {
		t.Errorf("ReadLayer(over limit) returned %d bytes with an error; want nil data", len(got))
	}
}

// TestReadLayerReturnsALayerAtTheLimit is the control: a layer exactly at the
// limit is accepted, so the refusal above cannot be bought by refusing
// everything.
func TestReadLayerReturnsALayerAtTheLimit(t *testing.T) {
	want := []byte("0123456789abcdef")
	got, err := registry.ReadLayer(&finiteLayerReader{data: want}, int64(len(want)))
	if err != nil {
		t.Fatalf("ReadLayer(at limit): %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("ReadLayer(at limit) = %q, want %q", got, want)
	}
}
