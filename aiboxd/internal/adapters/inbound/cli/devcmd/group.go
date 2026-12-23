package devcmd

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/tools/devgate/gates"
)

// This file is the two verb bodies. Each one parses its flags, resolves the
// group values, and hands plain values to internal/tools/devgate, which owns
// the gate logic. Nothing here knows what a step runs; nothing there knows what
// a flag is.

// env reads the process environment. It is a variable so the precedence is
// testable without touching the real environment.
var env = os.Getenv

// CheckCmd is `aiboxd dev check`.
func CheckCmd(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if isHelp(a) {
			fmt.Fprint(stdout, checkUsage())
			return options.ExitOK
		}
	}
	fs := CheckFlagSet()
	if code := parseArgs(fs, "check", args, stderr); code >= 0 {
		return code
	}
	g := ResolveGroupFlags(fs, env)
	root, err := RootDir()
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return options.ExitFail
	}
	floor := DefaultFloor
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "floor" {
			if v, perr := strconv.ParseFloat(f.Value.String(), 64); perr == nil {
				floor = v
			}
		}
	})
	opts := gates.CheckOptions{
		Go:        g.Go,
		Gofmt:     g.Gofmt,
		DirAiboxd: g.DirAiboxd,
		DirDemo:   g.DirDemo,
		Floor:     floor,
		ProtoAI:   defaultProtoAI,
		ProtoDemo: defaultProtoDemoDir,
		Root:      root,
	}
	return gates.Check(opts, stdout, stderr)
}

// ConformanceCmd is `aiboxd dev conformance`.
func ConformanceCmd(args []string, stdout, stderr io.Writer) int {
	for _, a := range args {
		if isHelp(a) {
			fmt.Fprint(stdout, conformanceUsage())
			return options.ExitOK
		}
	}
	fs := ConformanceFlagSet()
	if code := parseArgs(fs, "conformance", args, stderr); code >= 0 {
		return code
	}
	g := ResolveGroupFlags(fs, env)
	root, err := RootDir()
	if err != nil {
		fmt.Fprintf(stderr, "FAILED: %v\n", err)
		return options.ExitFail
	}
	opts := gates.ConformanceOptions{
		Go:             g.Go,
		Node:           g.Node,
		Npm:            g.Npm,
		Ldflags:        g.Ldflags,
		Root:           root,
		DirAiboxd:      g.DirAiboxd,
		DirConformance: g.DirConformance,
		TempBase:       env("TMPDIR"),
	}
	return gates.Conformance(opts, stdout, stderr)
}

// RootDir is the repository root: the directory holding Makefile, conformance/
// and aiboxd/. It is found by walking UP from the working directory, so the
// command works from the root and from inside the module.
func RootDir() (string, error) { return rootOf(os.Getwd) }

// rootOf is RootDir with the working-directory read injected.
func rootOf(getwd func() (string, error)) (string, error) {
	dir, err := getwd()
	if err != nil {
		return "", err
	}
	return findRoot(dir)
}

// findRoot walks up from dir to the first ancestor holding all three of
// Makefile, conformance/ and aiboxd/. None alone identifies this repository: a
// Makefile is common, and `conformance` may be a directory inside another
// project, so requiring the three together is what makes the answer this tree.
func findRoot(dir string) (string, error) {
	start := dir
	for {
		if isRoot(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no repository root (Makefile, conformance/, aiboxd/) above %s", start)
		}
		dir = parent
	}
}

// isRoot reports whether dir holds the three markers a repository root has.
func isRoot(dir string) bool {
	for _, name := range []string{"Makefile", "conformance", "aiboxd"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}
