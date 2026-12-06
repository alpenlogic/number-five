package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/alpenlogic/number-five/internal/calls"
)

// Serve closes calls and wakes listeners before draining HTTP handlers.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler, store *calls.Store) error {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 70 * time.Second, IdleTimeout: 75 * time.Second}
	result := make(chan error, 1)
	go func() { result <- srv.Serve(listener) }()
	select {
	case err := <-result:
		return errors.Join(err, store.Close())
	case <-ctx.Done():
	}
	storeErr := store.Close()
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := srv.Shutdown(drain)
	if err != nil {
		_ = srv.Close()
	}
	serveErr := <-result
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(storeErr, err, serveErr)
}
