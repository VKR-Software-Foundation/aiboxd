package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/shared/image"
)

// TestImageConfigValidate covers the only invariant ImageConfig enforces.
//
// An Env entry without "=" is not "a weird variable": it is a string the guest
// process environment cannot represent, and runc/O CI treat every element as
// "KEY=VALUE". Accepting it would put a bare word into Process.Env, where it
// changes nothing and hides the caller's mistake.
//
// OCI image spec field names (Entrypoint, Cmd, Env, User, WorkingDir,
// StopSignal) are Config's, from
// https://github.com/opencontainers/image-spec/blob/main/config.md, where Env
// is "a list of environment variables to set for the process ... Entries are
// in the form KEY=VALUE".
func TestImageConfigValidate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     image.ImageConfig
		wantErr bool
	}{
		{name: "empty is valid", cfg: image.ImageConfig{}},
		{
			name: "fully populated",
			cfg: image.ImageConfig{
				Entrypoint: []string{"/bin/server"},
				Cmd:        []string{"--port", "8080"},
				Env:        []string{"PATH=/usr/bin", "HOME=/root"},
				User:       "1000:1000",
				WorkingDir: "/app",
				StopSignal: "SIGTERM",
				Labels:     map[string]string{"org.example": "1"},
			},
		},
		{name: "empty value is a legal KEY=VALUE", cfg: image.ImageConfig{Env: []string{"TERM="}}},
		{name: "key with no value rejected", cfg: image.ImageConfig{Env: []string{"PATH"}}, wantErr: true},
		{name: "empty env entry rejected", cfg: image.ImageConfig{Env: []string{""}}, wantErr: true},
		{name: "second bad entry is found too", cfg: image.ImageConfig{Env: []string{"A=1", "B"}}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Validate() = nil, want an error for %+v", tt.cfg.Env)
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

// TestImageConfigValidateNamesTheOffendingEntry pins that the error says which
// entry it rejected: an env validation error that only says "invalid env" is
// useless when an image carries forty variables.
func TestImageConfigValidateNamesTheOffendingEntry(t *testing.T) {
	cfg := image.ImageConfig{Env: []string{"A=1", "NO_SEPARATOR"}}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "NO_SEPARATOR") {
		t.Errorf("error %q does not name the offending entry NO_SEPARATOR", msg)
	}
	if !strings.Contains(msg, "KEY=VALUE") {
		t.Errorf("error %q does not say the required form KEY=VALUE", msg)
	}
}
