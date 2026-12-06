package codexruntime

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// errGuard wraps a guard failure at submission, so it keeps its meaning
// (such as mcpserver.ErrFenced) rather than reading as an unavailable host.
var errGuard = errors.New("guard")

// Host is the Codex host that started this process, as captured at startup.
// Its endpoint qualifies (§11) only while this process has not been
// reparented, the parent is the same process incarnation (by start time, not
// only its ID), the socket is this user's and the same socket file seen first
// (replacement fences it; a configured symlink, as Codex makes for its daemon
// socket, must be this user's and is followed to that file), and the connection that carries the request is
// served by that parent. Only a direct local launch passes; a wrapper, a
// remote launcher or a host replaced since startup is refused rather than
// matched by name or home.
type Host struct {
	parent      int
	parentStart string
	// ppid reads this process's current parent; os.Getppid outside tests.
	ppid func() int

	mu     sync.Mutex
	socket *fileID
}

type fileID struct{ dev, ino uint64 }

// StartupHost captures the spawning host; call it once, at startup.
func StartupHost() (*Host, error) {
	parent := os.Getppid()
	start, err := procStart(parent)
	if err != nil {
		return nil, fmt.Errorf("the Codex host that started this server cannot be identified: %w", err)
	}
	return &Host{parent: parent, parentStart: start, ppid: os.Getppid}, nil
}

// Submit is Queue.Submit for this host. On one connection, after checking
// that the spawning host serves it, it initializes, reads the thread
// (metadata only: it must be thread itself, idle or active), builds the hint
// (reading live trust), runs guard, then sends thread/queue/add. It never starts, resumes or steers a thread.
// Acceptance means queued, not woken or read.
func (h *Host) Submit(ctx context.Context, socket, thread string, hint func() string, guard func() error) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	path, err := h.checkProcess(socket)
	if err != nil {
		return false, err
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	pid, uid, err := peer(conn.(*net.UnixConn))
	if err != nil {
		return false, err
	}
	if pid != h.parent || uid != os.Getuid() {
		return false, errors.New("the host endpoint is served by a different process than the Codex host that started this server")
	}
	ws, err := dialWebSocket(conn)
	if err != nil {
		return false, err
	}
	defer ws.close()
	if err := loadedOn(ws, thread); err != nil {
		return false, err
	}
	text := hint()
	if err := guard(); err != nil {
		return false, fmt.Errorf("%w: %w", errGuard, err)
	}
	id, err := newUUID()
	if err != nil {
		return false, err
	}
	if err := ws.send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "thread/queue/add", "params": map[string]any{
		"threadId": thread, "clientUserMessageId": id,
		"input": []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}},
	}}); err != nil {
		return true, err // a partial write may still have reached the host
	}
	raw, err := ws.result(3)
	if errors.Is(err, errRejected) {
		return false, err // the host answered: nothing was queued
	}
	if err != nil {
		return true, err
	}
	var res struct {
		QueuedSubmission struct {
			ID                  string `json:"id"`
			ClientUserMessageID string `json:"clientUserMessageId"`
		} `json:"queuedSubmission"`
	}
	if json.Unmarshal(raw, &res) != nil || res.QueuedSubmission.ID == "" || res.QueuedSubmission.ClientUserMessageID != id {
		return true, errors.New("thread/queue/add: unexpected result")
	}
	return true, nil
}

// checkProcess checks what needs no connection: not reparented, the same
// parent incarnation, and the socket this user's and the same file as at the
// first check. It returns the path to dial: socket, or the file a symlink of
// this user's at socket resolves to, so the file checked is the file dialed.
func (h *Host) checkProcess(socket string) (string, error) {
	if h.ppid() != h.parent {
		return "", errors.New("this server's Codex host has exited (it was reparented)")
	}
	if start, err := procStart(h.parent); err != nil || start != h.parentStart {
		return "", errors.New("this server's Codex host is no longer the process that started it")
	}
	path, info, err := resolveSocket(socket, os.Getuid())
	if err != nil {
		return "", err
	}
	st := info.Sys().(*syscall.Stat_t)
	id := fileID{uint64(st.Dev), uint64(st.Ino)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.socket == nil {
		h.socket = &id
	} else if *h.socket != id {
		return "", errors.New("the host endpoint was replaced since it was first checked")
	}
	return path, nil
}

func newUUID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
