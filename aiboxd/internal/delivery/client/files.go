package client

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
func (c *Client) WriteFiles(ctx context.Context, sessionID, cwd string, files []File) error {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, &buf)
	if err != nil {
		return fmt.Errorf("build the POST request: %w", err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	if !isSuccess(resp) {
		return readAPIError(resp)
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
func (c *Client) ReadFile(ctx context.Context, sessionID, path, cwd string) (io.ReadCloser, error) {
	body, err := json.Marshal(fsPathRequest{Path: path, Cwd: cwd})
	if err != nil {
		return nil, fmt.Errorf("encode the read request: %w", err)
	}
	route := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/fs/read"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+route, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build the POST request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", route, err)
	}
	if !isSuccess(resp) {
		// readAPIError reads the body it is given; close it here because the
		// caller is not handed a reader to close on this path.
		err := readAPIError(resp)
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
func (c *Client) Mkdir(ctx context.Context, sessionID, path, cwd string) error {
	return c.do(ctx, http.MethodPost,
		"/v2/sandboxes/sessions/"+url.PathEscape(sessionID)+"/fs/mkdir",
		nil, fsPathRequest{Path: path, Cwd: cwd}, nil)
}
