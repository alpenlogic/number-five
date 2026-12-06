package codexruntime

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeAppServer serves the host side: the WebSocket handshake, then answer
// for each JSON-RPC request. It records every method it receives.
type fakeAppServer struct {
	socket  string
	accept  string // overrides Sec-WebSocket-Accept when set
	ping    bool   // sends a ping before the first answer
	answer  func(method string, params json.RawMessage) any
	mu      sync.Mutex
	methods []string
	params  map[string]json.RawMessage
}

// hangUp, as an answer, closes the connection without replying.
type hangUp struct{}

func startFake(t *testing.T, f *fakeAppServer) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "cxa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f.socket = filepath.Join(dir, "s")
	l, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
}

func (f *fakeAppServer) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	req, err := http.ReadRequest(r)
	if err != nil {
		return
	}
	// The RFC 6455 GUID written out here, not wsGUID, so a wrong constant in
	// the client cannot also make this server agree with it.
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	if f.accept != "" {
		accept = f.accept
	}
	c.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n"))
	ws := &wsConn{conn: c, r: r}
	pinged := false
	for {
		msg, err := ws.read()
		if err != nil {
			return
		}
		var m struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		json.Unmarshal(msg, &m)
		f.mu.Lock()
		f.methods = append(f.methods, m.Method)
		if f.params == nil {
			f.params = map[string]json.RawMessage{}
		}
		f.params[m.Method] = m.Params
		f.mu.Unlock()
		if m.ID == nil {
			continue
		}
		if f.ping && !pinged {
			serverFrame(c, 0x9, []byte("p"))
			pinged = true
		}
		serverFrame(c, 0x1, []byte(`{"method":"some/notification","params":{}}`))
		out := map[string]any{"jsonrpc": "2.0", "id": *m.ID}
		switch v := f.answer(m.Method, m.Params).(type) {
		case hangUp:
			return
		case error:
			out["error"] = map[string]any{"code": -1, "message": v.Error()}
		default:
			out["result"] = v
		}
		data, _ := json.Marshal(out)
		serverFrame(c, 0x1, data)
	}
}

// serverFrame writes an unmasked frame, as a server does.
func serverFrame(c net.Conn, op byte, payload []byte) {
	head := []byte{0x80 | op}
	if n := len(payload); n < 126 {
		head = append(head, byte(n))
	} else if n <= 0xFFFF {
		head = append(head, 126)
		head = binary.BigEndian.AppendUint16(head, uint16(n))
	} else {
		head = append(head, 127)
		head = binary.BigEndian.AppendUint64(head, uint64(n))
	}
	c.Write(append(head, payload...))
}

// host answers as a 0.167.1 app server would for threadA in state kind, and
// accepts the queue request; override changes the answer for one method.
func host(kind string, override map[string]func(json.RawMessage) any) func(string, json.RawMessage) any {
	return func(method string, params json.RawMessage) any {
		if f := override[method]; f != nil {
			return f(params)
		}
		switch method {
		case "thread/read":
			var p struct {
				ThreadID     string `json:"threadId"`
				IncludeTurns *bool  `json:"includeTurns"`
			}
			json.Unmarshal(params, &p)
			if p.ThreadID != threadA || p.IncludeTurns == nil || *p.IncludeTurns {
				return errString("bad thread/read params")
			}
			return map[string]any{"thread": map[string]any{"id": threadA, "status": map[string]any{"type": kind}}}
		case "thread/queue/add":
			var p struct {
				ClientUserMessageID string `json:"clientUserMessageId"`
			}
			json.Unmarshal(params, &p)
			return map[string]any{"queuedSubmission": map[string]any{"id": "q-1", "clientUserMessageId": p.ClientUserMessageID}}
		}
		return map[string]any{}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

// selfHost is a Host whose spawning process is this test process, which
// serves the fake app server.
func selfHost(t *testing.T) *Host {
	t.Helper()
	start, err := procStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	return &Host{parent: os.Getpid(), parentStart: start, ppid: os.Getpid}
}

func (f *fakeAppServer) sent() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.methods, ",")
}

func submit(t *testing.T, h *Host, f *fakeAppServer, guard func() error) (bool, error) {
	t.Helper()
	if guard == nil {
		guard = func() error { return nil }
	}
	return h.Submit(context.Background(), f.socket, threadA, func() string { return `5XB ring: kind="call"` }, guard)
}

func TestSubmitQueuesOnTheCheckedConnection(t *testing.T) {
	f := &fakeAppServer{answer: host("idle", nil), ping: true}
	startFake(t, f)
	sent, err := submit(t, selfHost(t), f, nil)
	if !sent || err != nil {
		t.Fatalf("submit: %v %v", sent, err)
	}
	if got := f.sent(); got != "initialize,initialized,thread/read,thread/queue/add" {
		t.Fatalf("methods %s", got)
	}
	var init struct {
		Capabilities struct {
			ExperimentalAPI bool `json:"experimentalApi"`
		} `json:"capabilities"`
	}
	json.Unmarshal(f.params["initialize"], &init)
	var add struct {
		ThreadID            string `json:"threadId"`
		ClientUserMessageID string `json:"clientUserMessageId"`
		Input               []struct {
			Type, Text   string
			TextElements []any `json:"text_elements"`
		} `json:"input"`
	}
	json.Unmarshal(f.params["thread/queue/add"], &add)
	if !init.Capabilities.ExperimentalAPI || add.ThreadID != threadA || len(add.ClientUserMessageID) != 36 ||
		len(add.Input) != 1 || add.Input[0].Type != "text" || !strings.HasPrefix(add.Input[0].Text, "5XB ring:") || add.Input[0].TextElements == nil {
		t.Fatalf("initialize %s, queue/add %s", f.params["initialize"], f.params["thread/queue/add"])
	}
}

func TestSubmitQueuesOnlyAnEligibleThreadItself(t *testing.T) {
	for _, kind := range []string{"notLoaded", "systemError", ""} {
		f := &fakeAppServer{answer: host(kind, nil)}
		startFake(t, f)
		if sent, err := submit(t, selfHost(t), f, nil); sent || err == nil || strings.Contains(f.sent(), "queue") {
			t.Errorf("%q: sent %v err %v methods %s", kind, sent, err, f.sent())
		}
	}
}

func TestSubmitRefusesBadHandshakeAndOversize(t *testing.T) {
	f := &fakeAppServer{answer: host("idle", nil), accept: "wrong"}
	startFake(t, f)
	if sent, err := submit(t, selfHost(t), f, nil); sent || err == nil {
		t.Fatal("a bad WebSocket accept was trusted")
	}
	f = &fakeAppServer{answer: host("idle", map[string]func(json.RawMessage) any{
		"thread/read": func(json.RawMessage) any { return map[string]any{"pad": strings.Repeat("x", maxMessage)} }})}
	startFake(t, f)
	if sent, err := submit(t, selfHost(t), f, nil); sent || err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized: %v %v", sent, err)
	}
}

func TestSubmitOutcomes(t *testing.T) {
	cases := map[string]struct {
		override func(json.RawMessage) any
		sent     bool
	}{
		"refused":   {func(json.RawMessage) any { return errString("archived thread") }, false},
		"no answer": {func(json.RawMessage) any { return hangUp{} }, true},
		"wrong echo": {func(json.RawMessage) any {
			return map[string]any{"queuedSubmission": map[string]any{"id": "q", "clientUserMessageId": "other"}}
		}, true},
		"no submission": {func(json.RawMessage) any { return map[string]any{} }, true},
	}
	for name, c := range cases {
		f := &fakeAppServer{answer: host("active", map[string]func(json.RawMessage) any{"thread/queue/add": c.override})}
		startFake(t, f)
		sent, err := submit(t, selfHost(t), f, nil)
		if err == nil || sent != c.sent {
			t.Errorf("%s: sent %v err %v", name, sent, err)
		}
	}
}

func TestSubmitRunsTheGuardLastAndChecksTheHost(t *testing.T) {
	f := &fakeAppServer{answer: host("idle", nil)}
	startFake(t, f)
	refused := errString("fenced")
	if sent, err := submit(t, selfHost(t), f, func() error { return refused }); sent || !errors.Is(err, refused) || strings.Contains(f.sent(), "queue") {
		t.Fatalf("guard: %v %v %s", sent, err, f.sent())
	}
	other := selfHost(t)
	other.parent = os.Getppid()
	other.parentStart, _ = procStart(other.parent)
	other.ppid = func() int { return other.parent }
	if _, err := submit(t, other, f, nil); err == nil || !strings.Contains(err.Error(), "different process") {
		t.Fatalf("socket served by another process than the parent: %v", err)
	}
	moved := selfHost(t)
	moved.ppid = func() int { return 1 }
	if _, err := submit(t, moved, f, nil); err == nil || !strings.Contains(err.Error(), "reparented") {
		t.Fatalf("reparented: %v", err)
	}
	stale := selfHost(t)
	stale.parentStart = "0.000001"
	if _, err := submit(t, stale, f, nil); err == nil || !strings.Contains(err.Error(), "no longer") {
		t.Fatalf("replaced parent: %v", err)
	}
	// The socket file seen first is pinned; a replacement is refused.
	h := selfHost(t)
	if _, err := submit(t, h, f, nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(f.socket)
	l, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := submit(t, h, f, nil); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("replaced socket: %v", err)
	}
}

// Codex links its configured socket path to the socket in its daemon
// directory; the link is followed, and the target it resolved to is pinned.
func TestSubmitFollowsTheHostSocketLink(t *testing.T) {
	f := &fakeAppServer{answer: host("idle", nil)}
	startFake(t, f)
	target := f.socket
	f.socket = filepath.Join(filepath.Dir(target), "link")
	if err := os.Symlink(target, f.socket); err != nil {
		t.Fatal(err)
	}
	h := selfHost(t)
	if sent, err := submit(t, h, f, nil); !sent || err != nil {
		t.Fatalf("linked socket: %v %v", sent, err)
	}
	// Retargeting the link to another socket fences it.
	other := filepath.Join(filepath.Dir(target), "other")
	l, err := net.Listen("unix", other)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	os.Remove(f.socket)
	if err := os.Symlink(other, f.socket); err != nil {
		t.Fatal(err)
	}
	if _, err := submit(t, h, f, nil); err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("retargeted link: %v", err)
	}
	// A link to something other than a socket is refused.
	plain := filepath.Join(filepath.Dir(target), "plain")
	os.WriteFile(plain, nil, 0o600)
	os.Remove(f.socket)
	os.Symlink(plain, f.socket)
	if _, err := submit(t, selfHost(t), f, nil); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("link to a file: %v", err)
	}
	// A dangling link is refused.
	os.Remove(plain)
	if _, err := submit(t, selfHost(t), f, nil); err == nil {
		t.Fatal("dangling link accepted")
	}
}

// The worked example in RFC 6455 §1.3.
func TestAcceptMatchesTheRFCExample(t *testing.T) {
	if got := acceptFor("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("accept %s", got)
	}
}
