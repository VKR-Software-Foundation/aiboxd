package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestCompletionBashQuotingPreservesCandidatesAndPaths(t *testing.T) {
	code, script, stderr := runCLI("completion", "bash")
	if code != 0 || stderr != "" {
		t.Fatalf("completion bash exited %d with stderr %q", code, stderr)
	}
	for _, bad := range []string{
		"COMPREPLY=( $(compgen",
		"COMPREPLY=($(compgen",
	} {
		if strings.Contains(script, bad) {
			t.Errorf("bash completion assigns COMPREPLY from unquoted command substitution (%q):\n%s", bad, script)
		}
	}
	for _, want := range []string{
		"while IFS= read -r line",
		`COMPREPLY+=("$line")`,
		`COMPREPLY+=("$cand")`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("bash completion script lacks %q:\n%s", want, script)
		}
	}

	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "aiboxd.bash")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatalf("write bash script: %v", err)
	}
	if out, err := exec.Command(bashPath, "-n", scriptPath).CombinedOutput(); err != nil {
		t.Fatalf("bash -n failed: %v\n%s", err, out)
	}

	t.Run("candidates", func(t *testing.T) {
		driver := `source "$1"
aiboxd() { printf '%s\n' 'alpha' 'two words' 'star*name' 'dollar$sign'; }
COMP_WORDS=(aiboxd '')
COMP_CWORD=1
_aiboxd
printf '%s\n' "${#COMPREPLY[@]}"
printf '<%s>\n' "${COMPREPLY[@]}"
`
		driverPath := filepath.Join(dir, "candidates.sh")
		if err := os.WriteFile(driverPath, []byte(driver), 0o600); err != nil {
			t.Fatalf("write driver: %v", err)
		}
		out, err := exec.Command(bashPath, driverPath, scriptPath).CombinedOutput()
		if err != nil {
			t.Fatalf("bash candidate smoke failed: %v\n%s", err, out)
		}
		got := parseCompreply(t, string(out))
		assertStringSet(t, got, []string{"alpha", "two words", "star*name", "dollar$sign"})
	})

	t.Run("file paths with spaces and glob chars", func(t *testing.T) {
		filesDir := filepath.Join(dir, "files")
		if err := os.MkdirAll(filesDir, 0o755); err != nil {
			t.Fatalf("mkdir files: %v", err)
		}
		names := []string{"a b.txt", "star*name.txt", "starXname.txt"}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(filesDir, name), []byte("x"), 0o600); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		driver := `source "$1"
aiboxd() { printf '%s\n' ':file'; }
COMP_WORDS=(aiboxd install -config '')
COMP_CWORD=3
_aiboxd
printf '%s\n' "${#COMPREPLY[@]}"
printf '<%s>\n' "${COMPREPLY[@]}"
`
		driverPath := filepath.Join(dir, "file_paths.sh")
		if err := os.WriteFile(driverPath, []byte(driver), 0o600); err != nil {
			t.Fatalf("write driver: %v", err)
		}
		cmd := exec.Command(bashPath, driverPath, scriptPath)
		cmd.Dir = filesDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash file-path smoke failed: %v\n%s", err, out)
		}
		got := parseCompreply(t, string(out))
		assertStringSet(t, got, names)
	})

	t.Run("dir paths with spaces and glob chars", func(t *testing.T) {
		dirsRoot := filepath.Join(dir, "dirs")
		if err := os.MkdirAll(dirsRoot, 0o755); err != nil {
			t.Fatalf("mkdir dirs: %v", err)
		}
		names := []string{"sub dir", "glob*dir"}
		for _, name := range names {
			if err := os.MkdirAll(filepath.Join(dirsRoot, name), 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", name, err)
			}
		}
		driver := `source "$1"
aiboxd() { printf '%s\n' ':dir'; }
COMP_WORDS=(aiboxd install -assets-dir '')
COMP_CWORD=3
_aiboxd
printf '%s\n' "${#COMPREPLY[@]}"
printf '<%s>\n' "${COMPREPLY[@]}"
`
		driverPath := filepath.Join(dir, "dir_paths.sh")
		if err := os.WriteFile(driverPath, []byte(driver), 0o600); err != nil {
			t.Fatalf("write driver: %v", err)
		}
		cmd := exec.Command(bashPath, driverPath, scriptPath)
		cmd.Dir = dirsRoot
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash dir-path smoke failed: %v\n%s", err, out)
		}
		got := parseCompreply(t, string(out))
		assertStringSet(t, got, names)
	})
}

func parseCompreply(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) == 0 {
		t.Fatalf("compreply driver produced no output")
	}
	count, err := strconv.Atoi(lines[0])
	if err != nil {
		t.Fatalf("compreply count %q: %v", lines[0], err)
	}
	if len(lines)-1 != count {
		t.Fatalf("compreply count = %d but got %d entries: %q", count, len(lines)-1, out)
	}
	got := make([]string, 0, count)
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "<") || !strings.HasSuffix(line, ">") {
			t.Fatalf("malformed compreply entry %q", line)
		}
		got = append(got, strings.TrimSuffix(strings.TrimPrefix(line, "<"), ">"))
	}
	return got
}

func assertStringSet(t *testing.T, got, want []string) {
	t.Helper()
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if strings.Join(g, "\n") != strings.Join(w, "\n") {
		t.Errorf("got %q, want %q", g, w)
	}
}
