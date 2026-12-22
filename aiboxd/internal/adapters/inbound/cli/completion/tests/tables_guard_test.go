package tests

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
)

func TestCompletionGroupVerbsMatchCLIHelpTables(t *testing.T) {
	for _, group := range []string{"sandbox", "fs", "sandbox-dev", "assets", "sdk"} {
		t.Run(group, func(t *testing.T) {
			page := rootcli.Commands[group].Usage()
			want := usageCommands(t, page)
			if len(want) == 0 {
				t.Fatalf("help page for %s has no COMMANDS rows:\n%s", group, page)
			}
			code, stdout, stderr := runComplete(t, group, "")
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %s '' exited %d with stderr %q", group, code, stderr)
			}
			for _, verb := range want {
				if !hasCandidate(stdout, verb) {
					t.Errorf("__complete %s '' does not offer help-table verb %q:\n%s", group, verb, stdout)
				}
			}
			for _, got := range candidateValues(stdout) {
				if containsString(want, got) {
					continue
				}
				if group == "sandbox" {
					// Sandbox aliases are compared against the canonical CLI
					// table in TestCompletionSandboxAliasesMatchCanonicalCLITable.
					continue
				}
				if got == "help" {
					// The fs group accepts `fs help` even though its COMMANDS
					// table lists only the three filesystem verbs.
					continue
				}
				t.Errorf("__complete %s '' offers %q, which is not in its help-table COMMANDS", group, got)
			}
		})
	}
}

func TestCompletionInstallFlagsMatchCLIHelpTables(t *testing.T) {
	for _, cmd := range []string{"install", "uninstall"} {
		t.Run(cmd, func(t *testing.T) {
			page := rootcli.Commands[cmd].Usage()
			want := usageFlagNames(t, page)
			code, stdout, stderr := runComplete(t, cmd, "-")
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %s - exited %d with stderr %q", cmd, code, stderr)
			}
			var got []string
			for _, value := range candidateValues(stdout) {
				got = append(got, strings.TrimPrefix(value, "-"))
			}
			assertStringSet(t, got, want)
		})
	}
}

func TestCompletionSandboxAliasesMatchCanonicalCLITable(t *testing.T) {
	canonical := canonicalSandboxAliases(t)
	wantVerbs := usageCommands(t, rootcli.Commands["sandbox"].Usage())
	code, stdout, stderr := runComplete(t, "sandbox", "")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete sandbox '' exited %d with stderr %q", code, stderr)
	}
	extra := map[string]bool{}
	for _, got := range candidateValues(stdout) {
		if !containsString(wantVerbs, got) {
			extra[got] = true
		}
	}
	for alias := range canonical {
		if !extra[alias] {
			t.Errorf("completion sandbox does not offer canonical alias %q", alias)
		}
	}
	for alias := range extra {
		if _, ok := canonical[alias]; !ok {
			t.Errorf("completion sandbox offers %q, which is not an alias in the canonical CLI table", alias)
		}
	}
	for alias, target := range canonical {
		t.Run(alias, func(t *testing.T) {
			if !containsString(wantVerbs, target) {
				t.Errorf("canonical alias %q -> %q, but %q is not in the sandbox COMMANDS table", alias, target, target)
			}
			codeA, outA, errA := runComplete(t, "sandbox", alias, "-")
			codeB, outB, errB := runComplete(t, "sandbox", target, "-")
			if codeA != 0 || errA != "" || codeB != 0 || errB != "" {
				t.Fatalf("flag completion exited (%d, %q) / (%d, %q)", codeA, errA, codeB, errB)
			}
			if outA != outB {
				t.Errorf("flag completion for alias %q differs from target %q:\n%s\n---\n%s", alias, target, outA, outB)
			}
			pageCodeA, pageA, pageErrA := runCLI("sandbox", alias, "-h")
			pageCodeB, pageB, pageErrB := runCLI("sandbox", target, "-h")
			if pageCodeA != 0 || pageErrA != "" || pageCodeB != 0 || pageErrB != "" {
				t.Fatalf("help pages exited (%d, %q) / (%d, %q)", pageCodeA, pageErrA, pageCodeB, pageErrB)
			}
			if pageA != pageB {
				t.Errorf("help page for alias %q differs from target %q", alias, target)
			}
		})
	}
}

func usageSectionBody(page, header string) string {
	for _, block := range strings.Split(page, "\n\n") {
		lines := strings.Split(block, "\n")
		if len(lines) > 0 && lines[0] == header {
			return strings.Join(lines[1:], "\n")
		}
	}
	return ""
}

func usageCommands(t *testing.T, page string) []string {
	t.Helper()
	body := usageSectionBody(page, "COMMANDS")
	if strings.TrimSpace(body) == "" {
		t.Fatalf("help page has no COMMANDS section:\n%s", page)
	}
	var out []string
	for _, line := range strings.Split(body, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 {
			out = append(out, fields[0])
		}
	}
	return out
}

func usageFlagNames(t *testing.T, page string) []string {
	t.Helper()
	seen := map[string]bool{}
	var out []string
	for _, header := range []string{"OPTIONS", "GLOBAL OPTIONS", "RUN OPTIONS"} {
		body := usageSectionBody(page, header)
		if body == "" {
			continue
		}
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "-") {
				continue
			}
			fields := strings.Fields(trimmed)
			name := strings.TrimPrefix(fields[0], "-")
			if name != "" && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("help page has no OPTIONS flags:\n%s", page)
	}
	sort.Strings(out)
	return out
}

func canonicalSandboxAliases(t *testing.T) map[string]string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := moduleRoot(t, filepath.Dir(thisFile))
	path := filepath.Join(root, "internal", "adapters", "inbound", "cli", "daemonverbs", "sandbox", "group.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse canonical sandbox table %s: %v", path, err)
	}
	out := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if name.Name != "sandboxVerbAliases" || i >= len(vs.Values) {
				continue
			}
			lit, ok := vs.Values[i].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				k, ok1 := kv.Key.(*ast.BasicLit)
				v, ok2 := kv.Value.(*ast.BasicLit)
				if !ok1 || !ok2 || k.Kind != token.STRING || v.Kind != token.STRING {
					continue
				}
				key, err1 := strconv.Unquote(k.Value)
				val, err2 := strconv.Unquote(v.Value)
				if err1 != nil || err2 != nil {
					t.Fatalf("unquote sandbox alias entry %s -> %s: %v / %v", k.Value, v.Value, err1, err2)
				}
				out[key] = val
			}
		}
		return true
	})
	if len(out) == 0 {
		t.Fatalf("did not find sandboxVerbAliases in %s", path)
	}
	return out
}

func moduleRoot(t *testing.T, start string) string {
	t.Helper()
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", start)
		}
		dir = parent
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
