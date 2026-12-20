package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// This file pins client.WriteFiles, client.ReadFile and client.Mkdir against the fs routes, whose wire
// shapes were read out of handlers_fs.go and handlers_fs_read_mkdir.go (and the
// conformance driver, conformance/fs-write.mjs):
//
//   - client.WriteFiles posts gzip(tar) with Content-Type application/gzip and the base
//     directory in the x-cwd HEADER, not the body (handlers_fs.go:91-101,
//     write-file-archive.js). Success is `{}` (handlers_fs.go:139-140).
//   - client.ReadFile posts {path, cwd} JSON and answers application/octet-stream with
//     the raw bytes on success, a 404 for a missing file, and an empty 200 for an
//     empty one (handlers_fs_read_mkdir.go:100-165).
//   - client.Mkdir posts {path, cwd} JSON and answers `{}` (handlers_fs_read_mkdir.go:94).
//     A relative path REQUIRES an absolute cwd (handlers_fs_read_mkdir.go:285-291).

// untarGz decodes a gzip'd tar and returns the entries in order, so a test can
// assert exactly what the client put in the archive rather than trusting a length.
func untarGz(t *testing.T, b []byte) []struct {
	Name    string
	Mode    int64
	Content string
} {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("the body is not gzip: %v", err)
	}
	defer gz.Close()
	var out []struct {
		Name    string
		Mode    int64
		Content string
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("the body is not tar: %v", err)
		}
		data, _ := io.ReadAll(tr)
		out = append(out, struct {
			Name    string
			Mode    int64
			Content string
		}{Name: h.Name, Mode: h.Mode, Content: string(data)})
	}
}

// TestWriteFilesPostsAGzipTarWithTheBaseInXCwd is the whole request: the method,
// the path, the two headers the route reads, the auth header, and an archive
// whose entries carry the name, mode and content the caller passed.
//
// MUTATION: put cwd in the body instead of the header → red, because the server
// answers 400 "x-cwd header is required" (handlers_fs.go:97). Write the content
// with mode 0 → red on the mode assertion.
func TestWriteFilesPostsAGzipTarWithTheBaseInXCwd(t *testing.T) {
	var gotMethod, gotPath, gotCT, gotCwd, gotAccept, gotAuth string
	var body []byte
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotCT, gotCwd = r.Header.Get("Content-Type"), r.Header.Get("x-cwd")
		gotAccept, gotAuth = r.Header.Get("Accept"), r.Header.Get("Authorization")
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	})

	files := []client.File{
		{Name: "notes/README.md", Mode: 0o644, Content: []byte("hello\n")},
		{Name: "run.sh", Mode: 0o755, Content: []byte("#!/bin/sh\necho hi\n")},
	}
	if err := c.WriteFiles(context.Background(), "sess_sb-7", "/vercel/sandbox", files); err != nil {
		t.Fatalf("WriteFiles: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/fs/write" {
		t.Errorf("WriteFiles sent %s %s, want POST .../fs/write", gotMethod, gotPath)
	}
	if gotCT != "application/gzip" {
		t.Errorf("Content-Type = %q, want application/gzip", gotCT)
	}
	if gotCwd != "/vercel/sandbox" {
		t.Errorf("x-cwd = %q, want /vercel/sandbox: the base is a HEADER, not part of the body",
			gotCwd)
	}
	if !strings.Contains(gotAccept, "application/json") {
		t.Errorf("Accept = %q, want application/json", gotAccept)
	}
	if gotAuth != "Bearer test-token" {
		t.Errorf("Authorization = %q", gotAuth)
	}

	entries := untarGz(t, body)
	if len(entries) != 2 {
		t.Fatalf("the archive has %d entries, want 2: %+v", len(entries), entries)
	}
	if entries[0].Name != "notes/README.md" || entries[0].Mode != 0o644 ||
		entries[0].Content != "hello\n" {
		t.Errorf("entry 0 = %+v, want notes/README.md mode 0644 content \"hello\\n\"", entries[0])
	}
	if entries[1].Name != "run.sh" || entries[1].Mode != 0o755 ||
		entries[1].Content != "#!/bin/sh\necho hi\n" {
		t.Errorf("entry 1 = %+v, want run.sh mode 0755 with its script", entries[1])
	}
}

// TestWriteFilesSurfacesTheDaemonCode keeps a refused archive a *client.Error.
//
// MUTATION: return the bare status → red on Code.
func TestWriteFilesSurfacesTheDaemonCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"code":"path_escapes_base","message":"entry \"../x\" escapes the base"}}`)
	})

	err := c.WriteFiles(context.Background(), "sess_sb-7", "/vercel/sandbox",
		[]client.File{{Name: "../x", Mode: 0o644, Content: []byte("x")}})
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the 400 is %T (%v), not a *client.Error", err, err)
	}
	if apiErr.Code != "path_escapes_base" {
		t.Errorf("Error.Code = %q, want path_escapes_base", apiErr.Code)
	}
}

// TestReadFilePostsPathAndCwdAndReturnsTheBytes pins the read request and the raw
// success body.
//
// MUTATION: decode the response as JSON → red, because the body is the file's
// bytes and a "{}" fixture would not decode them. Omit cwd from the body → red on
// the body assertion (and a relative path would be refused server-side).
func TestReadFilePostsPathAndCwdAndReturnsTheBytes(t *testing.T) {
	var gotMethod, gotPath, gotAccept string
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAccept = r.Method, r.URL.Path, r.Header.Get("Accept")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, "file contents\n")
	})

	rc, err := c.ReadFile(context.Background(), "sess_sb-7", "notes/README.md", "/vercel/sandbox")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)

	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/fs/read" {
		t.Errorf("ReadFile sent %s %s, want POST .../fs/read", gotMethod, gotPath)
	}
	if !strings.Contains(gotAccept, "application/octet-stream") {
		t.Errorf("Accept = %q, want application/octet-stream", gotAccept)
	}
	if gotBody["path"] != "notes/README.md" {
		t.Errorf("the read body has path=%v", gotBody["path"])
	}
	if gotBody["cwd"] != "/vercel/sandbox" {
		t.Errorf("the read body has cwd=%v, want /vercel/sandbox", gotBody["cwd"])
	}
	if string(got) != "file contents\n" {
		t.Errorf("ReadFile returned %q, want the raw bytes", got)
	}
}

// TestReadFileSurfaces404 is the designed missing-file path: a *client.Error with
// file_not_found, and a closed body rather than a reader.
//
// MUTATION: return the error body as a ReadCloser → red, because err is nil.
func TestReadFileSurfaces404(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"file_not_found","message":"no such file"}}`)
	})

	rc, err := c.ReadFile(context.Background(), "sess_sb-7", "/nope", "")
	if err == nil {
		if rc != nil {
			rc.Close()
		}
		t.Fatal("a 404 was returned as a reader")
	}
	if rc != nil {
		t.Errorf("ReadFile returned a reader %v alongside the error", rc)
	}
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "file_not_found" {
		t.Fatalf("ReadFile error = %v (code %q), want file_not_found", err, codeOf(err))
	}
}

// TestMkdirPostsPathAndCwd is the mkdir request: {path, cwd} as JSON, `{}` as the
// answer. The path is the one the caller named even when it is absolute, which is
// what the route resolves (normalizePath.js:19).
//
// MUTATION: send the path in a header → red, because the body has no path.
func TestMkdirPostsPathAndCwd(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	})

	if err := c.Mkdir(context.Background(), "sess_sb-7", "nested/dir", "/vercel/sandbox"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/fs/mkdir" {
		t.Errorf("Mkdir sent %s %s, want POST .../fs/mkdir", gotMethod, gotPath)
	}
	if gotBody["path"] != "nested/dir" {
		t.Errorf("the mkdir body has path=%v, want nested/dir", gotBody["path"])
	}
	if gotBody["cwd"] != "/vercel/sandbox" {
		t.Errorf("the mkdir body has cwd=%v, want /vercel/sandbox", gotBody["cwd"])
	}
}

// TestMkdirSurfacesTheDaemonCode keeps a refused mkdir a *client.Error.
//
// MUTATION: return the bare status → red on Code.
func TestMkdirSurfacesTheDaemonCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":{"code":"guest_command_failed","message":"mkdir -p failed"}}`)
	})

	err := c.Mkdir(context.Background(), "sess_sb-7", "/x/y", "")
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the 409 is %T (%v), not a *client.Error", err, err)
	}
	if apiErr.Code != "guest_command_failed" {
		t.Errorf("Error.Code = %q, want guest_command_failed", apiErr.Code)
	}
}
