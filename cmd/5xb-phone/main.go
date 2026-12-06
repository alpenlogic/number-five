// 5xb-phone is a person's vPhone as a local service. It holds one
// enrolled number, keeps its conversations and serves the phone API to client
// applications over a private Unix socket.
//
//	5xb-phone serve -state-dir DIR [-switch-url URL] [-public-switch-url URL] [-socket PATH]
//	5xb-phone client add -state-dir DIR -name NAME -token-file PATH
//	5xb-phone client remove -state-dir DIR -name NAME
//	5xb-phone client list -state-dir DIR
//
// DIR is the number's own state directory, enrolled by the account holder
// (5xb-account). No agent may use the same number.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/alpenlogic/number-five/internal/address"
	"github.com/alpenlogic/number-five/internal/admin"
	"github.com/alpenlogic/number-five/internal/onboarding"
	"github.com/alpenlogic/number-five/internal/phone"
)

var errUsage = errors.New("usage: 5xb-phone serve -state-dir DIR | 5xb-phone client add|remove|list -state-dir DIR")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "5xb-phone:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errs io.Writer) error {
	switch {
	case len(args) >= 1 && args[0] == "serve":
		return serve(ctx, args[1:], out, errs)
	case len(args) >= 2 && args[0] == "client":
		return client(ctx, args[1], args[2:], out, errs)
	}
	return errUsage
}

// enrolledNumber reads the state directory's number without changing
// anything, so a mistyped path creates nothing.
func enrolledNumber(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("-state-dir is required")
	}
	b, err := os.ReadFile(filepath.Join(dir, "identity.json"))
	if err != nil {
		return "", errors.New("no enrolled number in that state directory; the account holder enrolls one with 5xb-account")
	}
	var id struct {
		VN string `json:"vn"`
	}
	if json.Unmarshal(b, &id) != nil || !address.ValidVN(id.VN) {
		return "", errors.New("the state directory's identity is invalid")
	}
	return id.VN, nil
}

func serve(ctx context.Context, args []string, out, errs io.Writer) error {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	f.SetOutput(errs)
	dir := f.String("state-dir", "", "the enrolled number's private state directory (required)")
	backend := f.String("switch-url", "http://127.0.0.1:8087", "the switch")
	public := f.String("public-switch-url", "", "entity-facing switch origin; defaults to -switch-url")
	socket := f.String("socket", "", "API socket, in a directory private to this user (default DIR/api.sock)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errUsage
	}
	vn, err := enrolledNumber(*dir)
	if err != nil {
		return err
	}
	line, err := onboarding.Open(onboarding.Config{StateDir: *dir, SwitchURL: *backend, PublicURL: *public})
	if err != nil {
		return err
	}
	defer line.Close()
	store, err := phone.OpenStore(ctx, *dir, vn)
	if err != nil {
		return err
	}
	defer store.Close()
	if *socket == "" {
		*socket = filepath.Join(*dir, "api.sock")
	}
	// macOS allows 103 bytes, and the system's own error does not say so.
	if len(*socket) > 103 {
		return fmt.Errorf("the socket path %s is longer than 103 bytes; choose a shorter one with -socket", *socket)
	}
	l, err := admin.Listen(*socket)
	if err != nil {
		return err
	}
	service := &phone.Service{Number: vn, Store: store, Line: line}
	if err := store.Recover(ctx); err != nil {
		l.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &http.Server{Handler: service.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	done := make(chan struct{})
	go func() {
		service.Run(ctx)
		close(done)
	}()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		// Let a send in progress record its outcome; event streams are cut.
		bound, release := context.WithTimeout(context.Background(), 10*time.Second)
		defer release()
		service.Stop()
		if server.Shutdown(bound) != nil {
			server.Close()
		}
	}()
	fmt.Fprintf(out, "5xb-phone: serving %s on %s\n", vn, *socket)
	err = server.Serve(l)
	cancel()
	<-stopped
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func client(ctx context.Context, verb string, args []string, out, errs io.Writer) error {
	f := flag.NewFlagSet("client "+verb, flag.ContinueOnError)
	f.SetOutput(errs)
	dir := f.String("state-dir", "", "the phone's state directory (required)")
	var name, file *string
	if verb == "add" || verb == "remove" {
		name = f.String("name", "", "the client's name (required)")
	}
	if verb == "add" {
		file = f.String("token-file", "", "new private file for the token, or - to print only the token, for piping into a secret store (required)")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errUsage
	}
	vn, err := enrolledNumber(*dir)
	if err != nil {
		return err
	}
	store, err := phone.OpenStore(ctx, *dir, vn)
	if err != nil {
		return err
	}
	defer store.Close()
	switch verb {
	case "add":
		return add(ctx, store, *name, *file, out)
	case "remove":
		return store.RemoveClient(ctx, *name)
	case "list":
		names, err := store.Clients(ctx)
		for _, n := range names {
			fmt.Fprintln(out, n)
		}
		return err
	}
	return errUsage
}

// add makes the token's file first, so a token is never registered and lost.
func add(ctx context.Context, store *phone.Store, name, file string, out io.Writer) error {
	if file == "" {
		return errors.New("-token-file is required")
	}
	if file == "-" {
		token, err := store.AddClient(ctx, name)
		if err == nil {
			_, err = fmt.Fprintln(out, token)
		}
		return err
	}
	w, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	token, err := store.AddClient(ctx, name)
	if err != nil {
		return errors.Join(err, w.Close(), os.Remove(file))
	}
	_, err = fmt.Fprintln(w, token)
	if err = errors.Join(err, w.Sync(), w.Close()); err != nil {
		return errors.Join(err, store.RemoveClient(ctx, name))
	}
	fmt.Fprintf(out, "5xb-phone: client %s added; its token is in %s\n", name, file)
	return nil
}
