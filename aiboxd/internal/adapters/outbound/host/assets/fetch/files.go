package fetch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FileSHA256 streams a file through sha256 and returns lowercase hex. The file
// is 100 MiB at most; nothing is buffered whole.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyFileSHA256 reports whether path hashes to want, and an error naming
// both values when it does not. It never writes: a caller decides whether a
// mismatch means "re-download because -force" or "fail".
func VerifyFileSHA256(path, want string) (bool, error) {
	got, err := FileSHA256(path)
	if err != nil {
		return false, fmt.Errorf("hash %s: %w", path, err)
	}
	if !strings.EqualFold(got, want) {
		return false, fmt.Errorf("%s: sha256 mismatch: expected %s, actual %s", path, want, got)
	}
	return true, nil
}

// FileSize is os.Stat's Size, with the stat error kept.
func FileSize(path string) (int64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("stat %s: %w", path, err)
	}
	return fi.Size(), nil
}

// InputArchives is the downloaded archives fetch verifies and extracts, in
// fetch order. They are INPUTS, not outputs: clean keeps them unless -all,
// because identical bytes on disk make the next fetch offline.
func (d Deps) InputArchives(dir string) []string {
	arch, err := d.arch()
	if err != nil {
		return nil
	}
	return []string{
		filepath.Join(dir, "kata", "kata-static-"+KataVersion+"-"+arch.Kata+".tar.zst"),
		filepath.Join(dir, FirecrackerDirName(),
			"firecracker-v"+FirecrackerVersion+"-"+arch.Firecracker+".tgz"),
	}
}

// InputArchives is InputArchives with the production dependencies.
func InputArchives(dir string) []string { return Deps{}.InputArchives(dir) }
