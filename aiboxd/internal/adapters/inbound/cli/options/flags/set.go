package flags

import (
	"flag"
	"fmt"
	"io"

	"aiboxd/internal/adapters/inbound/cli/options/assets"
	"aiboxd/internal/adapters/inbound/cli/options/model"
)

// NewFlagSet is an empty parse target with its own output.
func NewFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// RealFlagSet is `run`'s flag set with args applied and the chain NOT run.
func RealFlagSet(args ...string) *model.Options {
	fs := NewFlagSet()
	fs.SetOutput(io.Discard)
	o := RegisterFlags(fs)
	if err := fs.Parse(args); err != nil {
		panic(fmt.Sprintf("RealFlagSet: %v", err))
	}
	if err := assets.ResolveDefaultAssets(o); err != nil {
		panic(fmt.Sprintf("RealFlagSet: %v", err))
	}
	return o
}
