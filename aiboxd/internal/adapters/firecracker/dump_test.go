package firecracker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestZZZDumpProvenArtifacts is not an assertion: it is the report generator.
// It boots against the fake jailer and prints the generated fc.json, the
// jailer argv and the machine's accessors verbatim, so the exact bytes this
// adapter produces can be quoted instead of paraphrased.
//
// It asserts only that Boot succeeded, so it cannot pass while the artifact is
// absent, and it is skipped unless FIRECRACKER_DUMP is set.
func TestZZZDumpProvenArtifacts(t *testing.T) {
	if os.Getenv("FIRECRACKER_DUMP") == "" {
		t.Skip("set FIRECRACKER_DUMP=1 to print the generated artifacts")
	}
	h := newHarness(t, nil)
	spec := h.withWritable(t)
	m, err := h.rt.Boot(context.Background(), spec)
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(h.sandboxDir, "root", "fc.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pretty map[string]any
	if err := json.Unmarshal(raw, &pretty); err != nil {
		t.Fatal(err)
	}
	argv := h.readArgv(t)
	fmt.Printf("--- fc.json (%s) ---\n%s", filepath.Join(h.sandboxDir, "root", "fc.json"), raw)
	for i, a := range argv {
		fmt.Printf("argv[%02d] %q\n", i, a)
	}
	fmt.Printf("Ref=%v\nVsockPath=%q\nConsoleLogs=%q\nGuestNetwork=%+v\n",
		m.Ref(), m.VsockPath(), m.ConsoleLogs(), m.GuestNetwork())
}
