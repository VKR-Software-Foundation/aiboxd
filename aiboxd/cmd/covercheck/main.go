package main

import (
	"os"

	"aiboxd/internal/tools/covercheck"
)

func main() {
	os.Exit(covercheck.Run(os.Args[1:], os.Stdout, os.Stderr))
}
