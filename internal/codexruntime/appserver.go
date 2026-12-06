package codexruntime

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
)

// The host's app server listens on its Unix socket with WebSocket framing,
// one JSON-RPC object per text message (Codex 0.167.1,
// app-server-transport/src/transport/unix_socket.rs). This is the minimal,
// bounded client the loaded-thread check needs: no compression, no
// extensions, and only metadata requests.

const (
	maxMessage = 1 << 20
	wsGUID     = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
)

// eligible are the thread statuses (thread/read result.thread.status.type)
// that may receive a hint; notLoaded and systemError may not.
var eligible = map[string]bool{"idle": true, "active": true}

// errRejected is the host's own error answer to a request: it was received
// and refused, so nothing it asked for happened.
var errRejected = errors.New("the host refused the request")

// loadedOn opens an app-server session on ws (initialize with the
// experimental API the queue request needs, then initialized) and checks,
// with thread/read (metadata only), that the host reports thread itself as
// loaded: idle or active.
func loadedOn(ws *wsConn, thread string) error {
	if _, err := ws.call(1, "initialize", map[string]any{"clientInfo": map[string]any{"name": "5xb_codex_listener", "version": "1.0"}, "capabilities": map[string]any{"experimentalApi": true}}); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if err := ws.send(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}}); err != nil {
		return err
	}
	raw, err := ws.call(2, "thread/read", map[string]any{"threadId": thread, "includeTurns": false})
	if err != nil {
		return fmt.Errorf("thread/read: %w", err)
	}
	var res struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return errors.New("thread/read: malformed result")
	}
	if res.Thread.ID != thread {
		return errors.New("thread/read: the host answered for a different thread")
	}
	if !eligible[res.Thread.Status.Type] {
		return fmt.Errorf("the thread is %q on its host, not loaded", res.Thread.Status.Type)
	}
	return nil
}

type wsConn struct {
	conn net.Conn
	r    *bufio.Reader
}

// dialWebSocket performs the client handshake on conn.
func dialWebSocket(conn net.Conn) (*wsConn, error) {
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	k := base64.StdEncoding.EncodeToString(key)
	req := "GET / HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: " + k + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		return nil, err
	}
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || resp.Header.Get("Sec-WebSocket-Accept") != acceptFor(k) {
		return nil, errors.New("the host endpoint did not accept a WebSocket connection")
	}
	return &wsConn{conn: conn, r: r}, nil
}

// acceptFor is the Sec-WebSocket-Accept a server must answer for key
// (RFC 6455 §4.2.2).
func acceptFor(key string) string {
	sum := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// call sends a request and returns its result, skipping notifications.
func (w *wsConn) call(id int, method string, params any) (json.RawMessage, error) {
	if err := w.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	return w.result(id)
}

// result reads until the answer to request id; a host error answer wraps
// errRejected.
func (w *wsConn) result(id int) (json.RawMessage, error) {
	for {
		msg, err := w.read()
		if err != nil {
			return nil, err
		}
		var m struct {
			ID     *int            `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &m) != nil || m.ID == nil || *m.ID != id {
			continue
		}
		if m.Error != nil {
			return nil, fmt.Errorf("%w: %s", errRejected, m.Error.Message)
		}
		if m.Result == nil {
			return nil, errors.New("no result")
		}
		return m.Result, nil
	}
}

func (w *wsConn) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return w.writeFrame(0x1, data)
}

func (w *wsConn) close() { w.writeFrame(0x8, nil) }

// writeFrame writes one final, masked frame, as a client must.
func (w *wsConn) writeFrame(op byte, payload []byte) error {
	head := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		head = append(head, 0x80|byte(n))
	case n <= 0xFFFF:
		head = append(head, 0x80|126, byte(n>>8), byte(n))
	default:
		head = append(head, 0x80|127)
		head = binary.BigEndian.AppendUint64(head, uint64(n))
	}
	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return err
	}
	head = append(head, mask...)
	body := make([]byte, len(payload))
	for i, b := range payload {
		body[i] = b ^ mask[i%4]
	}
	_, err := w.conn.Write(append(head, body...))
	return err
}

// read returns the next text message, answering pings and bounding size.
func (w *wsConn) read() ([]byte, error) {
	var msg []byte
	for {
		var h [2]byte
		if _, err := io.ReadFull(w.r, h[:]); err != nil {
			return nil, err
		}
		fin, op, masked := h[0]&0x80 != 0, h[0]&0x0F, h[1]&0x80 != 0
		if h[0]&0x70 != 0 {
			return nil, errors.New("unexpected WebSocket extension bits")
		}
		n := uint64(h[1] & 0x7F)
		switch n {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(w.r, b[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(w.r, b[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(b[:])
		}
		if n > maxMessage || uint64(len(msg))+n > maxMessage {
			return nil, errors.New("host message too large")
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.r, mask[:]); err != nil {
				return nil, err
			}
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(w.r, payload); err != nil {
			return nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		switch op {
		case 0x9:
			if err := w.writeFrame(0xA, payload); err != nil {
				return nil, err
			}
			continue
		case 0xA:
			continue
		case 0x8:
			return nil, errors.New("the host closed the connection")
		case 0x1, 0x0:
			msg = append(msg, payload...)
		default:
			return nil, fmt.Errorf("unexpected WebSocket opcode %d", op)
		}
		if fin {
			return msg, nil
		}
	}
}
