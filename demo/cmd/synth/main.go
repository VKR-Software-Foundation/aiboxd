package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aiboxd/aiboxd/demo/internal/layers"
)

func main() {
	out := flag.String("out", "./layers", "directory to write synthetic layer tars into")
	flag.Parse()
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "synth: %v\n", err)
		os.Exit(1)
	}
	names, err := layers.WriteSynth(*out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "synth: %v\n", err)
		os.Exit(1)
	}
	for _, n := range names {
		p := filepath.Join(*out, n)
		st, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "synth: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("%-16s %6d bytes\n", n, st.Size())
	}
}
