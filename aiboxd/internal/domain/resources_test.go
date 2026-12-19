package domain

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestNewMemoryMiB(t *testing.T) {
	tests := []struct {
		name    string
		in      int
		want    MemoryMiB
		wantErr error
	}{
		{name: "minimum accepted", in: MinMemoryMiB, want: MemoryMiB(MinMemoryMiB)},
		{name: "above minimum accepted", in: 512, want: MemoryMiB(512)},
		{name: "large accepted", in: 2048, want: MemoryMiB(2048)},
		{name: "zero rejected", in: 0, wantErr: ErrInvalidMemory},
		{name: "negative rejected", in: -1, wantErr: ErrInvalidMemory},
		{name: "below minimum rejected", in: MinMemoryMiB - 1, wantErr: ErrInvalidMemory},
		{name: "well below minimum rejected", in: 64, wantErr: ErrInvalidMemory},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewMemoryMiB(tt.in)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want errors.Is(_, %v)", err, tt.wantErr)
				}
				if got != 0 {
					t.Fatalf("got = %v, want zero value on rejection", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMinMemoryMiBIs256(t *testing.T) {
	// Measured floor, not a guess: `demo/jailer-net/run.sh --mem 256` was run
	// twice on this host, both guest consoles reached
	// kata-containers.target, and the second reported "after 3s". 512 MiB
	// failed once in an earlier session and 2 GiB was the prior working value.
	// Changing this constant must be a measured decision, so it is pinned
	// here.
	if MinMemoryMiB != 256 {
		t.Fatalf("MinMemoryMiB = %d, want 256 (measured floor)", MinMemoryMiB)
	}
}

func TestMemoryMiBErrorsNameMinimum(t *testing.T) {
	_, err := NewMemoryMiB(MinMemoryMiB - 1)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), strconv.Itoa(MinMemoryMiB)) {
		t.Fatalf("error %q does not name the minimum %d", err.Error(), MinMemoryMiB)
	}
}

func TestNewVCPUs(t *testing.T) {
	tests := []struct {
		name    string
		in      int
		want    VCPUs
		wantErr error
	}{
		{name: "one accepted", in: 1, want: VCPUs(1)},
		{name: "four accepted", in: 4, want: VCPUs(4)},
		{name: "zero rejected", in: 0, wantErr: ErrInvalidVCPUs},
		{name: "negative rejected", in: -2, wantErr: ErrInvalidVCPUs},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewVCPUs(tt.in)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want errors.Is(_, %v)", err, tt.wantErr)
				}
				if got != 0 {
					t.Fatalf("got = %v, want zero value on rejection", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got = %v, want %v", got, tt.want)
			}
		})
	}
}
