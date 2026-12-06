// Package admin is the switch administrator's control surface: HTTP over a
// Unix socket that only the switch's own user can use. It is separate from
// the public listener and accepts no VN or account credential; a number can
// never administer the switch.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
	"github.com/alpenlogic/number-five/internal/protocol"
)

// Listen opens the control socket at path. Its directory must be private to
// this user: created 0700 when missing, refused when it is a symlink, not a
// directory, owned by another user or open to others. Listen never changes
// an existing directory's permissions. A stale socket left by an earlier
// process is replaced; any other file there is refused.
func Listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("cannot create the admin socket directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Getuid() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("admin socket directory %s must be a directory owned by this user with no group or other access", dir)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		// Replace only a stale socket: one nothing is listening on.
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("another process is serving the admin socket %s", path)
		} else if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("cannot tell whether the admin socket %s is in use: %w", path, err)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return &sameUser{l.(*net.UnixListener)}, nil
}

// sameUser accepts only connections whose peer runs as this user.
type sameUser struct{ *net.UnixListener }

func (l *sameUser) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		raw, err := c.SyscallConn()
		if err == nil {
			var uid int
			if uid, err = peerUID(raw); err == nil && uid != os.Getuid() {
				err = errors.New("peer is another user")
			}
		}
		if err != nil {
			c.Close()
			continue
		}
		return c, nil
	}
}

// Controller is what the socket administers.
type Controller interface {
	Announce(restartIn, downtime time.Duration, message string) (protocol.Maintenance, error)
	CancelMaintenance() (protocol.Maintenance, error)
	CurrentMaintenance() *protocol.Maintenance
	ActiveCalls() int
}

// Announcement is the body of POST /maintenance.
type Announcement struct {
	RestartInSeconds         int64  `json:"restartInSeconds"`
	EstimatedDowntimeSeconds int64  `json:"estimatedDowntimeSeconds"`
	Message                  string `json:"message,omitempty"`
}

// State is the answer to every /maintenance request.
type State struct {
	Maintenance *protocol.Maintenance `json:"maintenance"`
	ActiveCalls int                   `json:"activeCalls"`
}

func Handler(c Controller) http.Handler {
	m := http.NewServeMux()
	state := func(w http.ResponseWriter, n *protocol.Maintenance) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(State{Maintenance: n, ActiveCalls: c.ActiveCalls()})
	}
	fail := func(w http.ResponseWriter, code int, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(protocol.APIError{Code: err.Error()})
	}
	m.HandleFunc("GET /maintenance", func(w http.ResponseWriter, r *http.Request) { state(w, c.CurrentMaintenance()) })
	m.HandleFunc("POST /maintenance", func(w http.ResponseWriter, r *http.Request) {
		var a Announcement
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&a) != nil || dec.Decode(&struct{}{}) != io.EOF {
			fail(w, 400, errors.New("invalid_json")) // exactly one object
			return
		}
		// Bound the raw seconds before converting, so a huge value cannot
		// wrap into a short delay.
		if a.RestartInSeconds < 0 || a.RestartInSeconds > int64(calls.MaxRestartDelay/time.Second) ||
			a.EstimatedDowntimeSeconds < 0 || a.EstimatedDowntimeSeconds > int64(calls.MaxEstimatedDowntime/time.Second) {
			fail(w, 400, calls.ErrInvalid)
			return
		}
		n, err := c.Announce(time.Duration(a.RestartInSeconds)*time.Second, time.Duration(a.EstimatedDowntimeSeconds)*time.Second, a.Message)
		switch {
		case errors.Is(err, calls.ErrInvalid):
			fail(w, 400, err)
			return
		case errors.Is(err, calls.ErrShutdownCommitted):
			fail(w, 409, err)
			return
		case err != nil:
			fail(w, 503, err)
			return
		}
		state(w, &n)
	})
	m.HandleFunc("DELETE /maintenance", func(w http.ResponseWriter, r *http.Request) {
		n, err := c.CancelMaintenance()
		if errors.Is(err, calls.ErrShutdownCommitted) {
			fail(w, 409, err)
			return
		}
		if err != nil {
			fail(w, 404, err)
			return
		}
		state(w, &n)
	})
	return m
}

// Serve runs the control socket until ctx ends.
func Serve(ctx context.Context, l net.Listener, c Controller) error {
	srv := &http.Server{Handler: Handler(c), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Client calls the control socket at path.
func Client(path string) *http.Client {
	return &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}}
}
