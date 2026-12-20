package tests

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

func TestNewMemoryMiB(t *testing.T) {
	tests := []struct {
		name    string
		in      int
		want    sandbox.MemoryMiB
		wantErr error
	}{
		{name: "minimum accepted", in: sandbox.MinMemoryMiB, want: sandbox.MemoryMiB(sandbox.MinMemoryMiB)},
		{name: "above minimum accepted", in: 512, want: sandbox.MemoryMiB(512)},
		{name: "large accepted", in: 2048, want: sandbox.MemoryMiB(2048)},
		{name: "zero rejected", in: 0, wantErr: sandbox.ErrInvalidMemory},
		{name: "negative rejected", in: -1, wantErr: sandbox.ErrInvalidMemory},
		{name: "below minimum rejected", in: sandbox.MinMemoryMiB - 1, wantErr: sandbox.ErrInvalidMemory},
		{name: "well below minimum rejected", in: 64, wantErr: sandbox.ErrInvalidMemory},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sandbox.NewMemoryMiB(tt.in)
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
	if sandbox.MinMemoryMiB != 256 {
		t.Fatalf("MinMemoryMiB = %d, want 256 (measured floor)", sandbox.MinMemoryMiB)
	}
}

func TestMemoryMiBErrorsNameMinimum(t *testing.T) {
	_, err := sandbox.NewMemoryMiB(sandbox.MinMemoryMiB - 1)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), strconv.Itoa(sandbox.MinMemoryMiB)) {
		t.Fatalf("error %q does not name the minimum %d", err.Error(), sandbox.MinMemoryMiB)
	}
}

func TestNewVCPUs(t *testing.T) {
	tests := []struct {
		name    string
		in      int
		want    sandbox.VCPUs
		wantErr error
	}{
		{name: "one accepted", in: 1, want: sandbox.VCPUs(1)},
		{name: "four accepted", in: 4, want: sandbox.VCPUs(4)},
		{name: "zero rejected", in: 0, wantErr: sandbox.ErrInvalidVCPUs},
		{name: "negative rejected", in: -2, wantErr: sandbox.ErrInvalidVCPUs},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := sandbox.NewVCPUs(tt.in)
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
