package files

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"aiboxd/internal/adapters/outbound/client/transport"
)

// The filesystem verbs: upload a tree (WriteFiles), read one file (ReadFile),
// create a directory (Mkdir).

// File is one entry of a WriteFiles upload: its name relative to the base
// directory, its mode, and its content. It maps to one tar.TypeReg header, which
// is what the route's readTarGz decodes.
type File struct {
	Name    string
	Mode    int64
	Content []byte
}

// fsPathRequest is the {path, cwd} body the fs/read and fs/mkdir routes take.
// Cwd is omitempty so a caller with an absolute path sends no key, which is the
// call the SDK itself makes for readFile/mkdir.
type fsPathRequest struct {
	Path string `json:"path"`
	Cwd  string `json:"cwd,omitempty"`
}

// WriteFiles uploads files into the session under cwd.
//
// # The shape, from the route
//
// The body is gzip(tar) with Content-Type application/gzip, and the base
// directory travels in the `x-cwd` HEADER, not the body: the route requires it
// and refuses a request without one. Each File becomes one tar.TypeReg header
// with its name (relative to cwd), mode and content, which is exactly what the
// route's readTarGz decodes. Success is the empty JSON object.
//
// # Why in memory
//
// The route reads the whole archive before writing anything ("refuse the whole
// archive before writing"), and the SDK builds the tarball in memory too.
// Streaming would only change where the buffering lives, so it stays here where a
// test can read it back.
func WriteFiles(ctx context.Context, c *transport.Client, sessionID, cwd string, files []File) error {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		hdr := &tar.Header{
			Name:     f.Name,
			Mode:     f.Mode,
			Size:     int64(len(f.Content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("encode %q: %w", f.Name, err)
		}
		if _, err := tw.Write(f.Content); err != nil {
			return fmt.Errorf("encode %q: %w", f.Name, err)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close the tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("close the gzip: %w", err)
	}

	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/fs/write"
	req, err := c.StreamingRequest(ctx, http.MethodPost, path, &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Accept", "application/json")

	resp, err := c.StreamingDo(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	if !transport.IsSuccess(resp) {
		return transport.ReadAPIError(resp)
	}
	return nil
}

// ReadFile reads path in the session and returns its bytes for the caller to
// copy and close.
//
// The request is `{path, cwd}` JSON with Accept application/octet-stream; a
// success is the RAW file bytes — not JSON — so the body is handed back
// unread, and a missing file is a *Error with file_not_found. A cwd is needed
// only for a relative path, which is why it is omitempty on the request.
func ReadFile(ctx context.Context, c *transport.Client, sessionID, path, cwd string) (io.ReadCloser, error) {
	body, err := json.Marshal(fsPathRequest{Path: path, Cwd: cwd})
	if err != nil {
		return nil, fmt.Errorf("encode the read request: %w", err)
	}
	route := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/fs/read"
	req, err := c.StreamingRequest(ctx, http.MethodPost, route, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/octet-stream")

	resp, err := c.StreamingDo(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", route, err)
	}
	if !transport.IsSuccess(resp) {
		// ReadAPIError reads the body it is given; close it here because the
		// caller is not handed a reader to close on this path.
		err := transport.ReadAPIError(resp)
		resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// Mkdir creates path (and missing parents) in the session.
//
// The request is the same `{path, cwd}` body as ReadFile and the answer is the
// empty JSON object; the route's `mkdir -p` makes a second call on an existing
// directory a success rather than an EEXIST.
func Mkdir(ctx context.Context, c *transport.Client, sessionID, path, cwd string) error {
	return c.Do(ctx, http.MethodPost,
		"/v2/sandboxes/sessions/"+url.PathEscape(sessionID)+"/fs/mkdir",
		nil, fsPathRequest{Path: path, Cwd: cwd}, nil)
}
