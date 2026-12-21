package proc

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"fmt"
	"os"
	"strings"
)

// LogTail returns the last at most config.LogTailLines lines of the file at
// path, prefixed with the path, or "" when the file cannot be read or is empty.
//
// It is bounded for a reason: a VMM that panicked can emit thousands of lines,
// and an error string is read by a human.
func LogTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	s := strings.TrimRight(string(data), "\n")
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > config.LogTailLines {
		lines = lines[len(lines)-config.LogTailLines:]
	}
	return fmt.Sprintf("%s (last %d lines):\n%s", path, len(lines), strings.Join(lines, "\n"))
}
