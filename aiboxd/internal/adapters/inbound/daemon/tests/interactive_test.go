package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"bufio"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// interactiveResponse is the SDK's InteractiveSessionResponse
// (validators.js:153-156): both keys required, both strings. Declared locally so
// the RED run compiles before the production DTO exists.
type interactiveResponse struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func postInteractive(t *testing.T, h *harness, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/interactive", []byte(`{}`))
}

// TestOpenInteractiveOnReadySandboxReturnsURLAndToken pins the route contract:
// 200 with exactly {url, token}; the url is derived from the REQUEST (host and
// transport), never hardcoded; the token is the daemon's bearer token.
func TestOpenInteractiveOnReadySandboxReturnsURLAndToken(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "live")

	rec := postInteractive(t, h, created.Session.ID)
	wantStatus(t, rec, http.StatusOK)
	if keys := topLevelKeys(t, rec); len(keys) != 2 || keys[0] != "url" || keys[1] != "token" {
		t.Errorf("top-level keys = %v, want exactly [url token]", keys)
	}
	var got interactiveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v; body %s", err, rec.Body.String())
	}
	wantURL := "ws://example.com/v2/sandboxes/sessions/" + created.Session.ID + "/interactive/ws"
	if got.URL != wantURL {
		t.Errorf("url = %q, want %q", got.URL, wantURL)
	}
	if got.Token != testToken {
		t.Errorf("token = %q, want the daemon bearer token", got.Token)
	}

	// The scheme follows the request's transport: a TLS request advertises wss.
	r := httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/"+created.Session.ID+"/interactive", strings.NewReader("{}"))
	r.TLS = &tls.ConnectionState{}
	authed(r)
	tlsRec := httptest.NewRecorder()
	h.srv.ServeHTTP(tlsRec, r)
	wantStatus(t, tlsRec, http.StatusOK)
	var overTLS interactiveResponse
	if err := json.Unmarshal(tlsRec.Body.Bytes(), &overTLS); err != nil {
		t.Fatalf("unmarshal TLS response: %v", err)
	}
	wantTLS := "wss://example.com/v2/sandboxes/sessions/" + created.Session.ID + "/interactive/ws"
	if overTLS.URL != wantTLS {
		t.Errorf("TLS url = %q, want %q", overTLS.URL, wantTLS)
	}
}

// TestOpenInteractiveOnStoppedSandboxIs410SandboxStopped: openInteractive is
// withResume-wrapped in the SDK (sandbox.js:697), so a stopped sandbox with a
// preserved disk is the 410 sandbox_stopped resume signal.
func TestOpenInteractiveOnStoppedSandboxIs410SandboxStopped(t *testing.T) {
	h := newHarness(t)
	sessionID := h.servedThenStopped(t, "stopped")

	rec := postInteractive(t, h, sessionID)
	wantStatus(t, rec, http.StatusGone)
	if got := errorCode(t, rec); got != httpx.CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q; body %s", got, httpx.CodeSandboxStopped, rec.Body.String())
	}
}

// TestOpenInteractiveUnknownSessionIs404: an unknown session and a malformed
// session id both name no sandbox the client may see, so both are 404 — the
// strict ParseSessionID keeps "sess_a_2" from being read as a different sandbox.
func TestOpenInteractiveUnknownSessionIs404(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct{ name, id string }{
		{"unknown", "sess_ghost"},
		{"malformed", "not-a-session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postInteractive(t, h, tc.id)
			wantStatus(t, rec, http.StatusNotFound)
			if got := errorCode(t, rec); got != httpx.CodeSandboxNotFound {
				t.Errorf("error.code = %q, want %q; body %s", got, httpx.CodeSandboxNotFound, rec.Body.String())
			}
		})
	}
}

// TestInteractiveURLRejectsMissingToken: the returned url is dialable, but the
// WebSocket endpoint refuses a handshake with no credential or the wrong one —
// 401, never an accepted upgrade and never a Sec-WebSocket-Accept.
func TestInteractiveURLRejectsMissingToken(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "live")
	srv := httptest.NewServer(h.srv)
	defer srv.Close()
	got := openInteractiveOverHTTP(t, srv, created.Session.ID)
	path := requestURIPath(t, got.URL)

	for _, tc := range []struct{ name, auth string }{
		{"missing token", ""},
		{"wrong token", "Bearer not-the-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, hdr, conn := wsDial(t, srv, path, tc.auth, "dGhlIHNhbXBsZSBub25jZQ==")
			_ = conn.Close()
			if status == http.StatusSwitchingProtocols {
				t.Fatalf("handshake accepted (101) without a valid token")
			}
			if status != http.StatusUnauthorized && status != http.StatusForbidden {
				t.Fatalf("status = %d, want 401 or 403; body headers %v", status, hdr)
			}
			if accept := hdr.Get("Sec-WebSocket-Accept"); accept != "" {
				t.Errorf("refused handshake still sent Sec-WebSocket-Accept = %q", accept)
			}
		})
	}
}

// TestInteractiveURLClosesWithNotImplemented: with the correct token the
// endpoint performs the upgrade and then closes with a truthful close frame
// saying the PTY is not implemented yet.
func TestInteractiveURLClosesWithNotImplemented(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "live")
	srv := httptest.NewServer(h.srv)
	defer srv.Close()
	got := openInteractiveOverHTTP(t, srv, created.Session.ID)

	status, _, conn := wsDial(t, srv, requestURIPath(t, got.URL),
		"Bearer "+got.Token, "dGhlIHNhbXBsZSBub25jZQ==")
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", status)
	}
	code, reason := readCloseFrame(t, conn)
	if code != 1011 {
		t.Errorf("close code = %d, want 1011 (internal error / not implemented)", code)
	}
	lower := strings.ToLower(reason)
	if !strings.Contains(lower, "not implemented") {
		t.Errorf("close reason = %q, want it to mention not implemented", reason)
	}
	if !strings.Contains(lower, "pty") {
		t.Errorf("close reason = %q, want it to name the missing PTY", reason)
	}
}

// TestInteractiveHandshakeIsARealUpgrade proves the upgrade is genuine RFC 6455
// (not a fake 101): the status is 101 Switching Protocols and
// Sec-WebSocket-Accept is SHA-1(key + GUID), base64-encoded, per RFC 6455 §4.2.2.
func TestInteractiveHandshakeIsARealUpgrade(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "live")
	srv := httptest.NewServer(h.srv)
	defer srv.Close()
	got := openInteractiveOverHTTP(t, srv, created.Session.ID)

	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	status, hdr, _ := wsDial(t, srv, requestURIPath(t, got.URL), "Bearer "+got.Token, key)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101 Switching Protocols", status)
	}
	if up := hdr.Get("Upgrade"); !strings.EqualFold(up, "websocket") {
		t.Errorf("Upgrade header = %q, want websocket", up)
	}
	if conn := hdr.Get("Connection"); !strings.EqualFold(conn, "Upgrade") {
		t.Errorf("Connection header = %q, want Upgrade", conn)
	}
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	want := base64.StdEncoding.EncodeToString(sum[:])
	if want != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("test's RFC 6455 accept computation = %q, want the RFC example value", want)
	}
	if accept := hdr.Get("Sec-WebSocket-Accept"); accept != want {
		t.Errorf("Sec-WebSocket-Accept = %q, want %q", accept, want)
	}
}

// --- helpers ---------------------------------------------------------------

// openInteractiveOverHTTP calls the interactive route through the real listener
// so the returned url carries the listener's host and port and can be dialed.
func openInteractiveOverHTTP(t *testing.T, srv *httptest.Server, sessionID string) interactiveResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost,
		srv.URL+"/v2/sandboxes/sessions/"+sessionID+"/interactive",
		strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST interactive: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST interactive: status = %d, want 200; body %s", resp.StatusCode, body)
	}
	var out interactiveResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode interactive response: %v", err)
	}
	return out
}

// requestURIPath turns the advertised WebSocket URL into the request target a
// dialer sends on the wire.
func requestURIPath(t *testing.T, rawURL string) string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url %q: %v", rawURL, err)
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		t.Fatalf("url %q has scheme %q, want ws or wss", rawURL, u.Scheme)
	}
	return u.RequestURI()
}

// wsDial performs the client half of an RFC 6455 handshake over a raw TCP
// connection and returns the status, headers, and a connection whose Read still
// sees bytes the bufio.Reader already buffered (the close frame can arrive in
// the same packet as the 101 response).
func wsDial(t *testing.T, srv *httptest.Server, path, auth, key string) (int, http.Header, net.Conn) {
	t.Helper()
	addr := srv.Listener.Addr().String()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}

	var req strings.Builder
	req.WriteString("GET " + path + " HTTP/1.1\r\n")
	req.WriteString("Host: " + addr + "\r\n")
	req.WriteString("Upgrade: websocket\r\n")
	req.WriteString("Connection: Upgrade\r\n")
	req.WriteString("Sec-WebSocket-Key: " + key + "\r\n")
	req.WriteString("Sec-WebSocket-Version: 13\r\n")
	if auth != "" {
		req.WriteString("Authorization: " + auth + "\r\n")
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(conn, req.String()); err != nil {
		t.Fatalf("write handshake: %v", err)
	}

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	status, err := parseHTTPStatus(statusLine)
	if err != nil {
		t.Fatalf("status line %q: %v", statusLine, err)
	}
	hdr, err := textproto.NewReader(br).ReadMIMEHeader()
	if err != nil {
		t.Fatalf("read response headers: %v", err)
	}
	return status, http.Header(hdr), &bufferedConn{Conn: conn, r: br}
}

func parseHTTPStatus(line string) (int, error) {
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return 0, fmt.Errorf("not an HTTP status line")
	}
	return strconv.Atoi(fields[1])
}

// bufferedConn lets a test keep reading through the bufio.Reader used to parse
// the handshake response.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// readCloseFrame parses one server-to-client close frame and returns its status
// code and reason.
func readCloseFrame(t *testing.T, r io.Reader) (uint16, string) {
	t.Helper()
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		t.Fatalf("read close frame header: %v", err)
	}
	if opcode := head[0] & 0x0f; opcode != 0x8 {
		t.Fatalf("opcode = %d, want close (8)", opcode)
	}
	if head[0]&0x80 == 0 {
		t.Fatalf("close frame is not FIN")
	}
	if head[1]&0x80 != 0 {
		t.Fatalf("server frame is masked")
	}
	length := int(head[1] & 0x7f)
	if length > 125 {
		t.Fatalf("control frame payload = %d bytes, want <= 125", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		t.Fatalf("read close payload: %v", err)
	}
	if len(payload) < 2 {
		t.Fatalf("close payload = %d bytes, want >= 2 (status code)", len(payload))
	}
	return binary.BigEndian.Uint16(payload[:2]), string(payload[2:])
}
