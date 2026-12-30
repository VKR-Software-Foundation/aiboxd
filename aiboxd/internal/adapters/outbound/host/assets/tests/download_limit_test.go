package tests

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// TestFetchRejectsAnOversizedDownload: a mirror that declares or streams more
// than MaxArchiveBytes must be refused while copying, and the partial temp
// file removed.
func TestFetchRejectsAnOversizedDownload(t *testing.T) {
	const capBytes = 1024
	orig := fetch.MaxArchiveBytes
	fetch.MaxArchiveBytes = capBytes
	t.Cleanup(func() { fetch.MaxArchiveBytes = orig })

	oversized := strings.Repeat("x", capBytes+1)

	cases := []struct {
		name    string
		wantSub string
		body    http.HandlerFunc
	}{
		{
			name:    "declared content length",
			wantSub: "declares",
			body: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(len(oversized)))
				_, _ = w.Write([]byte(oversized))
			},
		},
		{
			name:    "streamed body without content length",
			wantSub: "sent more than",
			body: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(oversized))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.body)
			t.Cleanup(srv.Close)

			dir := filepath.Join(t.TempDir(), "assets")
			fcTgz := firecrackerArchivePath(dir)
			deps := testArchiveDeps()
			deps.ArchiveURLs[fcTgz] = srv.URL
			pinSyntheticFirecrackerOutputs(t, deps, dir)
			deps.Pins[fcTgz] = sha256Hex([]byte("irrelevant"))

			var stdout bytes.Buffer
			err := deps.FetchFirecrackerGroup(dir, false, &stdout)
			if err == nil {
				t.Fatalf("FetchFirecrackerGroup accepted an oversized download:\n%s", stdout.String())
			}
			if !errors.Is(err, fetch.ErrArchiveTooLarge) {
				t.Fatalf("err = %v, want it to wrap fetch.ErrArchiveTooLarge", err)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantSub)
			}
			if _, serr := os.Stat(fcTgz); !os.IsNotExist(serr) {
				t.Errorf("oversized download was installed at %s (err=%v)", fcTgz, serr)
			}
			entries, derr := os.ReadDir(filepath.Dir(fcTgz))
			if derr != nil {
				t.Fatalf("read archive dir: %v", derr)
			}
			for _, e := range entries {
				if !e.IsDir() {
					t.Errorf("temp file %q survived the oversized download", e.Name())
				}
			}
		})
	}
}
