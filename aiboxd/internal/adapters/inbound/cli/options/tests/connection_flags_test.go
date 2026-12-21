package tests

import (
	"flag"
	"reflect"
	"sort"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// TestRegisterConnectionFlagsIntoRegistersOnlyConnectionFlags pins the minimal
// client set: address, credential, token file and config, nothing daemon-wide.
func TestRegisterConnectionFlagsIntoRegistersOnlyConnectionFlags(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterConnectionFlagsInto(fs)

	var names []string
	fs.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })
	sort.Strings(names)
	want := []string{"auth-token", "config", "http", "token-file"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("RegisterConnectionFlagsInto registered %v, want %v", names, want)
	}
	if got := fs.Lookup("config").Usage; got != "TOML settings file; before or after the command" {
		t.Errorf("-config description = %q, want %q", got, "TOML settings file; before or after the command")
	}
	if got := fs.Lookup("token-file").DefValue; got != options.DefaultTokenPath() {
		t.Errorf("-token-file default = %q, want %q", got, options.DefaultTokenPath())
	}
	if got := fs.Lookup("http").Usage; got != "API listen address; empty runs the demo instead" {
		t.Errorf("-http description = %q", got)
	}
	if got := fs.Lookup("auth-token").Usage; got != "bearer token; else AIBOXD_AUTH_TOKEN, else a file" {
		t.Errorf("-auth-token description = %q", got)
	}
}
