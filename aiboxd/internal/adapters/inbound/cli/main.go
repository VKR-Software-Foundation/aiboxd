// Package cli is the aiboxd command surface: the root flag parsing, the verb
// dispatch table and every command body.
//
// It is an inbound adapter slice: it owns the command surface: dispatch, flags,
// verbs and the backend wiring. It may depend on the domain slices, outbound
// adapter facades and shared values; the rule is enforced by
// internal/adapters/inbound/cli/tests/imports_test.go.
//
// It is a library rather than package main so the entrypoint is a three-line
// file and so the surface is testable without building a binary. It is a
// runnable demonstration of the hexagonal service: the application layer wired
// against the in-memory fakes, so it runs on any host with no root, no
// Firecracker and no network.
//
// It is a harness, not a control plane: the fakes model no kernel behaviour.
package cli

import (
	"io"
)

// Run is the binary's whole body: parse argv, dispatch the command, return the
// process exit code.
//
// It is exported so cmd/aiboxd's main is os.Exit(cli.Run(...)) and nothing else,
// and so a test can drive the surface without a subprocess.
func Run(args []string, stdout, stderr io.Writer) int {
	return cliMain(args, stdout, stderr)
}
