package tests

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/alpenlogic/number-five/internal/vphone"
)

// Exercise real HTTP/1.1 serialization, connection handling, and cancellation over
// net.Pipe, so the suite also works in sandboxes that prohibit binding TCP ports.
type pipeListener struct {
	connections chan net.Conn
	done        chan struct{}
	once        sync.Once
}

func newListener() *pipeListener {
	return &pipeListener{connections: make(chan net.Conn), done: make(chan struct{})}
}
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connections:
		return localConnection{c}, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// The in-memory socket represents a loopback connection for local-only routes.
type localConnection struct{ net.Conn }

func (localConnection) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return pipeAddress{} }

type pipeAddress struct{}

func (pipeAddress) Network() string { return "pipe" }
func (pipeAddress) String() string  { return "blackboard.test:80" }
func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.connections <- server:
		return client, nil
	case <-ctx.Done():
		_ = client.Close()
		_ = server.Close()
		return nil, ctx.Err()
	case <-l.done:
		_ = client.Close()
		_ = server.Close()
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) client() *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: l.dial}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type testServer struct {
	URL    string
	Client *http.Client
	srv    *http.Server
	done   chan error
}

func startHTTP(t *testing.T, h http.Handler) *testServer {
	t.Helper()
	l := newListener()
	s := &testServer{URL: "http://blackboard.test", Client: l.client(), srv: &http.Server{Handler: h}, done: make(chan error, 1)}
	go func() { s.done <- s.srv.Serve(l) }()
	return s
}
func (s *testServer) Close() { s.Client.CloseIdleConnections(); _ = s.srv.Close(); <-s.done }
func (s *testServer) phone(token string) *vphone.Client {
	p := vphone.New(s.URL, token)
	p.HTTP = s.Client
	return p
}
