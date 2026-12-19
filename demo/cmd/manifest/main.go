package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/aiboxd/aiboxd/demo/internal/ext4"
	"github.com/aiboxd/aiboxd/demo/internal/manifest"
)

type diffArgs []string

func (d *diffArgs) String() string     { return fmt.Sprint([]string(*d)) }
func (d *diffArgs) Set(v string) error { *d = append(*d, v); return nil }

func main() {
	dir := flag.String("dir", "", "walk this directory")
	image := flag.String("ext4", "", "read this ext4 image without mounting")
	var diffs diffArgs
	flag.Var(&diffs, "diff", "compare two manifest json files (-diff a.json -diff b.json)")
	var ignore diffArgs
	flag.Var(&ignore, "ignore", "path prefix to exclude from -diff (repeatable)")
	flag.Parse()

	if len(diffs) > 0 {
		if err := runDiff([]string(diffs), []string(ignore)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if *dir == "" && *image == "" {
		fmt.Fprintln(os.Stderr, "manifest: one of -dir, -ext4 or -diff is required")
		os.Exit(2)
	}
	if *dir != "" && *image != "" {
		fmt.Fprintln(os.Stderr, "manifest: -dir and -ext4 are mutually exclusive")
		os.Exit(2)
	}

	var m *manifest.Manifest
	var err error
	if *dir != "" {
		m, err = manifest.FromTree(*dir)
	} else {
		m, err = ext4.FromExt4(*image)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "manifest: %v\n", err)
		os.Exit(1)
	}
	if err := m.WriteJSON(os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "manifest: %v\n", err)
		os.Exit(1)
	}
}

func runDiff(args []string, ignore []string) error {
	if len(args) != 2 {
		return fmt.Errorf("manifest: -diff needs exactly two files, got %d", len(args))
	}
	a, err := manifest.ReadJSONFile(args[0])
	if err != nil {
		return fmt.Errorf("read %s: %w", args[0], err)
	}
	b, err := manifest.ReadJSONFile(args[1])
	if err != nil {
		return fmt.Errorf("read %s: %w", args[1], err)
	}
	diffs := manifest.Compare(a, b)
	if len(ignore) > 0 {
		kept := diffs[:0]
		for _, d := range diffs {
			skip := false
			for _, p := range ignore {
				p = manifest.NormalizePath(p)
				if d.Path == p || strings.HasPrefix(d.Path, p+"/") {
					skip = true
					break
				}
			}
			if !skip {
				kept = append(kept, d)
			}
		}
		diffs = kept
	}
	if len(diffs) == 0 {
		fmt.Printf("diff: identical (%d entries, %d ignored prefixes)\n", len(a.Entries), len(ignore))
		return nil
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(diffs); err != nil {
		return err
	}
	return fmt.Errorf("manifest: %d difference(s)", len(diffs))
}
