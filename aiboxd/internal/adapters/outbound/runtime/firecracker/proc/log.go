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
// and an error string is read by a human. The read is bounded too: it walks
// backwards from the end of the file in chunks until it has the last
// config.LogTailLines lines or reaches the start, so a huge log is not read
// whole just to quote its tail.
func LogTail(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return ""
	}

	const chunkSize = 8 << 10
	var chunks [][]byte
	offset := info.Size()
	for offset > 0 {
		n := int64(chunkSize)
		if n > offset {
			n = offset
		}
		offset -= n
		chunk := make([]byte, n)
		if _, err := f.ReadAt(chunk, offset); err != nil {
			return ""
		}
		chunks = append(chunks, chunk)
		if newlinesInTail(chunks, config.LogTailLines) >= config.LogTailLines {
			break
		}
	}

	total := 0
	for _, c := range chunks {
		total += len(c)
	}
	buf := make([]byte, 0, total)
	for i := len(chunks) - 1; i >= 0; i-- {
		buf = append(buf, chunks[i]...)
	}

	s := strings.TrimRight(string(buf), "\n")
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > config.LogTailLines {
		lines = lines[len(lines)-config.LogTailLines:]
	}
	return fmt.Sprintf("%s (last %d lines):\n%s", path, len(lines), strings.Join(lines, "\n"))
}

// newlinesInTail counts newlines in chunks, ignoring the file's trailing run
// of newlines (which the output trims), stopping once max is reached. chunks[0]
// is the file's tail and the bytes are visited in reverse order.
func newlinesInTail(chunks [][]byte, max int) int {
	count := 0
	trailing := true
	for _, chunk := range chunks {
		for i := len(chunk) - 1; i >= 0; i-- {
			b := chunk[i]
			if trailing {
				if b == '\n' {
					continue
				}
				trailing = false
			}
			if b == '\n' {
				count++
				if count >= max {
					return count
				}
			}
		}
	}
	return count
}
