// Command aiboxd is the Firecracker/Kata sandbox daemon serving the Vercel
// Sandbox API.
//
// It is an entrypoint and nothing else: every flag, verb and command body lives
// in aiboxd/internal/adapters/inbound/cli, so this file exists only to bind the process's argv,
// streams and exit status to that library.
package main

import (
	"os"

	"aiboxd/internal/adapters/inbound/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
