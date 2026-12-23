package sandbox

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"

	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// interactiveBridge is the seam where a PTY-backed interactive terminal plugs in.
//
// Serve receives the raw WebSocket connection AFTER the RFC 6455 handshake has
// completed and the session's state has been checked, and owns everything that
// happens on the wire from then on: framing, PTY allocation, guest process
// spawn, and byte forwarding. The placeholder below is the only implementation
// today: it closes the connection with a truthful "PTY not implemented" close
// frame. A real implementation replaces this value and nothing else — the
// handshake, token check, routing, resume/410 behaviour and response DTO are
// already the production ones.
type interactiveBridge interface {
	Serve(ctx context.Context, conn net.Conn, sessionID string)
}

// notImplementedBridge is the placeholder interactiveBridge. It reports, in a
// standards-compliant WebSocket close frame, that the handshake succeeded but
// no PTY exists yet.
type notImplementedBridge struct{}

const (
	// wsCloseInternalError is RFC 6455 1011: the server accepted the request and
	// then encountered a condition that prevented it from fulfilling it. Here
	// that condition is the missing PTY implementation.
	wsCloseInternalError = 1011
	// wsNotImplementedReason is the human-readable half of the close frame. It
	// stays under the 123-byte control-frame payload limit and says plainly
	// what is missing.
	wsNotImplementedReason = "PTY not implemented yet: interactive terminals are not available"
)

func (notImplementedBridge) Serve(_ context.Context, conn net.Conn, _ string) {
	writeWSClose(conn, wsCloseInternalError, wsNotImplementedReason)
	_ = conn.Close()
}

// defaultInteractiveBridge is the bridge the route uses today.
var defaultInteractiveBridge interactiveBridge = notImplementedBridge{}

// handleInteractiveWS serves GET /v2/sandboxes/sessions/{sessionID}/interactive/ws.
//
// It performs the real RFC 6455 handshake — token check, Sec-WebSocket-Accept
// (SHA-1 of key + GUID, base64), 101 Switching Protocols — and hands the live
// socket to interactiveBridge. The placeholder bridge closes with 1011 and a
// readable reason; the handshake, auth and state checks are the production ones.
func (d Deps) handleInteractiveWS(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	// Re-check the credential at the endpoint itself with the same constant-time
	// comparison the dispatcher uses. The dispatcher has already run the gate;
	// this states that the endpoint itself will not upgrade a caller who does
	// not hold the token, and introduces no second auth surface.
	if err := httpx.Authorize(d.Token, r); err != nil {
		return err
	}
	_, sessionID, err := shared.SessionForServing(d.Repo, p)
	if err != nil {
		return err
	}
	if !isWebSocketUpgrade(r) {
		return httpx.Errorf(httpx.CodeBadRequest,
			"GET %s requires a WebSocket upgrade (Upgrade: websocket, Connection: Upgrade)", r.URL.Path)
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		return httpx.Errorf(httpx.CodeBadRequest, "missing Sec-WebSocket-Key header")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		return httpx.Errorf(httpx.CodeBadRequest,
			"unsupported Sec-WebSocket-Version %q; only 13 is supported",
			r.Header.Get("Sec-WebSocket-Version"))
	}

	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "websocket upgrade: hijack failed: %v", err)
	}
	// The hijacked connection owns the response now: no error can be written
	// through the dispatcher, so every path below closes the conn and returns
	// nil.
	response := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + wsAccept(key) + "\r\n\r\n"
	if _, err := io.WriteString(conn, response); err != nil {
		_ = conn.Close()
		return nil
	}
	// The server's bufio.Reader may already hold bytes the client sent after the
	// handshake; wrap the conn so the bridge sees them instead of losing them.
	wsConn := &hijackedConn{Conn: conn, r: brw.Reader}
	defaultInteractiveBridge.Serve(r.Context(), wsConn, sessionID)
	return nil
}

// isWebSocketUpgrade reports whether the request asks for a WebSocket upgrade.
// Connection is a comma-separated list, so it is tokenised rather than compared
// literally (RFC 6455 §4.1).
func isWebSocketUpgrade(r *http.Request) bool {
	return headerHasToken(r.Header, "Connection", "upgrade") &&
		headerHasToken(r.Header, "Upgrade", "websocket")
}

func headerHasToken(h http.Header, name, token string) bool {
	for _, value := range h.Values(name) {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// wsGUID is RFC 6455 §4.2.2's fixed GUID for Sec-WebSocket-Accept.
const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// wsAccept computes the RFC 6455 §4.2.2 Sec-WebSocket-Accept value.
func wsAccept(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// writeWSClose writes one unmasked server-to-client close frame (FIN + opcode
// 0x8) carrying a two-byte status code and a UTF-8 reason.
func writeWSClose(w io.Writer, code uint16, reason string) {
	if len(reason) > 123 {
		reason = reason[:123]
	}
	frame := make([]byte, 2+2+len(reason))
	frame[0] = 0x88 // FIN + close opcode
	frame[1] = byte(2 + len(reason))
	binary.BigEndian.PutUint16(frame[2:4], code)
	copy(frame[4:], reason)
	_, _ = w.Write(frame)
}

// hijackedConn re-exposes the server connection's buffered reader after Hijack,
// so bytes the client sent immediately after the handshake are not lost.
type hijackedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *hijackedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
